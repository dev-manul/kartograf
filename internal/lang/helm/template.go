package helm

import (
	"path"
	"regexp"
	"sort"
	"strings"
	"text/template/parse"

	"github.com/dev-manul/kartograf/internal/core/model"
	"github.com/dev-manul/kartograf/internal/lang/envref"
)

// span is a symbol that encloses a line range of a template file.
type span struct {
	fqn        string
	start, end int // 1-based lines, inclusive
}

type dotKind int

const (
	dotRoot    dotKind = iota // the chart's top-level context
	dotValues                 // rebound by `with` to a known values path
	dotUnknown                // rebound to something we cannot follow
)

// dot is what `.` means at a point of a template.
type dot struct {
	kind dotKind
	path []string
}

type refKey struct {
	from string
	kind model.EdgeKind
	to   string
	line int
}

type tplExtractor struct {
	fi         *model.FileIndex
	src        string
	lineStarts []int
	prefix     string
	defines    []span
	manifests  []span
	vars       map[string][]string // $name -> values path it was assigned
	seen       map[refKey]bool
}

func extractTemplate(fi *model.FileIndex, src, prefix string, skipRefs bool) {
	e := &tplExtractor{fi: fi, src: src, prefix: prefix, seen: map[refKey]bool{}}
	e.lineStarts = []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			e.lineStarts = append(e.lineStarts, i+1)
		}
	}
	e.scanDefines()
	e.scanManifests()
	e.scanEnv()
	if skipRefs {
		return
	}

	// SkipFuncCheck: Helm's function set (sprig, include, tpl, ...) is
	// not known to the parser and does not need to be.
	t := parse.New(fi.Path)
	t.Mode = parse.SkipFuncCheck
	trees := map[string]*parse.Tree{}
	if _, err := t.Parse(src, "", "", trees); err != nil {
		fi.HasErrors = true
		return
	}
	names := make([]string, 0, len(trees))
	for name := range trees {
		names = append(names, name)
	}
	sort.Strings(names)
	walked := map[*parse.Tree]bool{}
	for _, tree := range append([]*parse.Tree{t}, treesByName(trees, names)...) {
		if tree == nil || tree.Root == nil || walked[tree] {
			continue
		}
		walked[tree] = true
		e.vars = map[string][]string{}
		e.walk(tree.Root, dot{kind: dotRoot})
	}
	sort.SliceStable(fi.Refs, func(i, j int) bool { return fi.Refs[i].Line < fi.Refs[j].Line })
}

func treesByName(trees map[string]*parse.Tree, names []string) []*parse.Tree {
	out := make([]*parse.Tree, 0, len(names))
	for _, n := range names {
		out = append(out, trees[n])
	}
	return out
}

// line converts a byte offset into a 1-based line number.
func (e *tplExtractor) line(off int) int {
	return sort.Search(len(e.lineStarts), func(i int) bool { return e.lineStarts[i] > off })
}

// scanDefines finds `define`/`block` bodies. The parser keeps no end
// position for them, so the actions are matched with their `end` by
// hand.
func (e *tplExtractor) scanDefines() {
	type open struct {
		word, name, doc string
		start           int
	}
	src := e.src
	var stack []open
	comment, commentEnd := "", -1
	for i := 0; i < len(src); {
		j := strings.Index(src[i:], "{{")
		if j < 0 {
			return
		}
		start := i + j
		k := start + 2
		if k < len(src) && src[k] == '-' {
			k++
		}
		for k < len(src) && isSpace(src[k]) {
			k++
		}
		if strings.HasPrefix(src[k:], "/*") {
			c := strings.Index(src[k+2:], "*/")
			if c < 0 {
				return
			}
			closing := strings.Index(src[k+2+c:], "}}")
			if closing < 0 {
				return
			}
			comment, commentEnd = src[k+2:k+2+c], k+2+c+closing+2
			i = commentEnd
			continue
		}
		end := actionEnd(src, k)
		if end < 0 {
			return
		}
		body := src[k : end-2]
		w := 0
		for w < len(body) && body[w] >= 'a' && body[w] <= 'z' {
			w++
		}
		switch word := body[:w]; word {
		case "if", "with", "range":
			stack = append(stack, open{word: word})
		case "define", "block":
			o := open{word: word, name: quoted(body[w:]), start: start}
			if commentEnd >= 0 && strings.TrimSpace(src[commentEnd:start]) == "" {
				o.doc = strings.TrimSpace(comment)
			}
			stack = append(stack, o)
		case "end":
			if len(stack) == 0 {
				break
			}
			o := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if o.name == "" {
				break
			}
			fqn := o.name + "()"
			startLine := e.line(o.start)
			name := o.name
			if dotAt := strings.LastIndexByte(name, '.'); dotAt >= 0 && dotAt < len(name)-1 {
				name = name[dotAt+1:]
			}
			e.defines = append(e.defines, span{fqn: fqn, start: startLine, end: e.line(end - 1)})
			e.fi.Symbols = append(e.fi.Symbols, model.Symbol{
				Kind:      model.KindFunction,
				Name:      name,
				FQN:       fqn,
				Range:     model.Range{StartLine: startLine, StartCol: o.start - e.lineStarts[startLine-1] + 1, EndLine: e.line(end - 1), EndCol: 1},
				Signature: o.word + ` "` + o.name + `"`,
				Doc:       o.doc,
			})
		}
		i = end
	}
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// actionEnd returns the offset just past the `}}` closing the action
// that starts at from, skipping string and char literals.
func actionEnd(src string, from int) int {
	for i := from; i < len(src); i++ {
		switch src[i] {
		case '"', '\'':
			q := src[i]
			for i++; i < len(src) && src[i] != q; i++ {
				if src[i] == '\\' {
					i++
				}
			}
		case '`':
			for i++; i < len(src) && src[i] != '`'; i++ {
			}
		case '}':
			if i+1 < len(src) && src[i+1] == '}' {
				return i + 2
			}
		}
	}
	return -1
}

// quoted returns the first double-quoted string of s.
func quoted(s string) string {
	a := strings.IndexByte(s, '"')
	if a < 0 {
		return ""
	}
	b := strings.IndexByte(s[a+1:], '"')
	if b < 0 {
		return ""
	}
	return s[a+1 : a+1+b]
}

var kindLine = regexp.MustCompile(`^kind:\s*([A-Za-z][A-Za-z0-9]*)\s*$`)

// scanManifests declares one symbol per YAML document with a literal
// top-level `kind:`. Resource names are usually templated, so the
// symbol is named after the kind and located by its file.
func (e *tplExtractor) scanManifests() {
	lines := strings.Split(e.src, "\n")
	if n := len(lines); n > 1 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	base := strings.TrimSuffix(e.fi.Path, path.Ext(e.fi.Path))
	docStart := 1
	open := false
	closeDoc := func(end int) {
		if open {
			e.manifests[len(e.manifests)-1].end = end
			e.fi.Symbols[len(e.fi.Symbols)-1].Range.EndLine = end
			open = false
		}
	}
	for i, l := range lines {
		ln := i + 1
		if strings.HasPrefix(l, "---") && (len(l) == 3 || isSpace(l[3])) {
			closeDoc(ln - 1)
			docStart = ln + 1
			continue
		}
		if open {
			continue
		}
		m := kindLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if _, inDefine := e.enclosing(ln); inDefine {
			continue
		}
		fqn := base + "#" + m[1]
		e.manifests = append(e.manifests, span{fqn: fqn, start: docStart})
		e.fi.Symbols = append(e.fi.Symbols, model.Symbol{
			Kind:      model.KindClass,
			Name:      m[1],
			FQN:       fqn,
			Range:     model.Range{StartLine: docStart, StartCol: 1, EndCol: 1},
			Signature: "kind: " + m[1],
		})
		open = true
	}
	closeDoc(len(lines))
}

var envItem = regexp.MustCompile(`(?m)^[ \t]*- name:[ \t]*"?([A-Z][A-Z0-9_]*)"?[ \t]*$`)

// scanEnv declares the environment variables a template sets by name.
// Kubernetes object names are lower case, so an upper-case `- name:`
// list item is a container env entry.
func (e *tplExtractor) scanEnv() {
	for _, m := range envItem.FindAllStringSubmatchIndex(e.src, -1) {
		name := e.src[m[2]:m[3]]
		line := e.line(m[2])
		e.fi.Symbols = append(e.fi.Symbols, model.Symbol{
			Kind:      model.KindConstant,
			Name:      name,
			FQN:       envref.FQN(name),
			Range:     model.Range{StartLine: line, StartCol: 1, EndLine: line, EndCol: 1},
			Signature: "- name: " + name,
		})
	}
}

// enclosing returns the symbol a line belongs to: a named template
// first, the manifest around it otherwise.
func (e *tplExtractor) enclosing(line int) (fqn string, inDefine bool) {
	for _, d := range e.defines {
		if line >= d.start && line <= d.end {
			return d.fqn, true
		}
	}
	for _, m := range e.manifests {
		if line >= m.start && line <= m.end {
			return m.fqn, false
		}
	}
	return "", false
}

func (e *tplExtractor) addRef(kind model.EdgeKind, to string, resolved bool, pos parse.Pos) {
	line := e.line(int(pos))
	from, inDefine := e.enclosing(line)
	// A named template runs with whatever context its caller passes,
	// possibly from another chart, so its values references are a guess.
	if kind == model.EdgeReferences && inDefine {
		resolved = false
	}
	k := refKey{from, kind, to, line}
	if e.seen[k] {
		return
	}
	e.seen[k] = true
	e.fi.Refs = append(e.fi.Refs, model.Ref{From: from, Kind: kind, To: to, Resolved: resolved, Line: line})
}

func (e *tplExtractor) call(name string, pos parse.Pos) {
	if name != "" {
		e.addRef(model.EdgeCalls, name+"()", true, pos)
	}
}

func (e *tplExtractor) value(keys []string, pos parse.Pos, d dot) {
	if len(keys) > 0 {
		e.addRef(model.EdgeReferences, valuesFQN(e.prefix, keys), d.kind != dotUnknown, pos)
	}
}

func (e *tplExtractor) walk(n parse.Node, d dot) {
	switch n := n.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, c := range n.Nodes {
			e.walk(c, d)
		}
	case *parse.ActionNode:
		e.pipe(n.Pipe, d, true)
	case *parse.IfNode:
		e.pipe(n.Pipe, d, true)
		e.walk(n.List, d)
		e.walk(n.ElseList, d)
	case *parse.WithNode:
		keys, ok := e.pipePath(n.Pipe, d)
		e.pipe(n.Pipe, d, true)
		inner := dot{kind: dotUnknown}
		if ok {
			inner = dot{kind: dotValues, path: keys}
		}
		e.walk(n.List, inner)
		e.walk(n.ElseList, d)
	case *parse.RangeNode:
		// The loop variables hold items, not the collection.
		e.pipe(n.Pipe, d, false)
		e.walk(n.List, dot{kind: dotUnknown})
		e.walk(n.ElseList, d)
	case *parse.TemplateNode:
		e.call(n.Name, n.Pos)
		e.pipe(n.Pipe, d, false)
	}
}

// pipe walks a pipeline. With declare set, `$x := .Values.a.b` makes
// later `$x.c` resolve; any other assignment forgets the variable.
func (e *tplExtractor) pipe(p *parse.PipeNode, d dot, declare bool) {
	if p == nil {
		return
	}
	for _, c := range p.Cmds {
		e.cmd(c, d)
	}
	for _, v := range p.Decl {
		if declare && len(p.Decl) == 1 {
			if keys, ok := e.pipePath(p, d); ok {
				e.vars[v.Ident[0]] = keys
				continue
			}
		}
		delete(e.vars, v.Ident[0])
	}
}

// pipePath resolves a pipeline that is a single values expression.
func (e *tplExtractor) pipePath(p *parse.PipeNode, d dot) ([]string, bool) {
	if p == nil || len(p.Cmds) != 1 || len(p.Cmds[0].Args) != 1 {
		return nil, false
	}
	return e.argPath(p.Cmds[0].Args[0], d)
}

func (e *tplExtractor) argPath(a parse.Node, d dot) ([]string, bool) {
	switch a := a.(type) {
	case *parse.FieldNode:
		return fieldPath(a.Ident, d)
	case *parse.VariableNode:
		return e.varPath(a.Ident)
	case *parse.DotNode:
		if d.kind == dotValues {
			return append([]string{}, d.path...), true
		}
	case *parse.PipeNode:
		return e.pipePath(a, d)
	}
	return nil, false
}

// fieldPath resolves `.a.b` to a path under Values.
func fieldPath(ident []string, d dot) ([]string, bool) {
	if d.kind == dotValues {
		return append(append([]string{}, d.path...), ident...), true
	}
	if ident[0] == "Values" {
		return append([]string{}, ident[1:]...), true
	}
	return nil, false
}

// varPath resolves `$.Values.a` and `$x.a` for a tracked `$x`.
func (e *tplExtractor) varPath(ident []string) ([]string, bool) {
	if ident[0] == "$" {
		if len(ident) > 1 && ident[1] == "Values" {
			return append([]string{}, ident[2:]...), true
		}
		return nil, false
	}
	if base, ok := e.vars[ident[0]]; ok {
		return append(append([]string{}, base...), ident[1:]...), true
	}
	return nil, false
}

func (e *tplExtractor) cmd(c *parse.CommandNode, d dot) {
	args := c.Args
	if id, ok := args[0].(*parse.IdentifierNode); ok && len(args) > 1 {
		switch id.Ident {
		case "include":
			if s, ok := args[1].(*parse.StringNode); ok {
				e.call(s.Text, id.Pos)
			}
		case "index", "get", "hasKey":
			// Literal keys extend the path: index .Values.a "b" is a.b.
			keys, ok := e.argPath(args[1], d)
			if !ok {
				break
			}
			n := 2
			for ; n < len(args); n++ {
				s, isStr := args[n].(*parse.StringNode)
				if !isStr {
					break
				}
				keys = append(keys, s.Text)
			}
			if n > 2 {
				at := d
				if _, isVar := args[1].(*parse.VariableNode); isVar {
					at = dot{kind: dotRoot}
				}
				e.value(keys, args[1].Position(), at)
				args = append([]parse.Node{args[0]}, args[n:]...)
			}
		}
	}
	for _, a := range args {
		e.arg(a, d)
	}
}

func (e *tplExtractor) arg(a parse.Node, d dot) {
	switch a := a.(type) {
	case *parse.FieldNode:
		if keys, ok := fieldPath(a.Ident, d); ok {
			e.value(keys, a.Pos, d)
		}
	case *parse.VariableNode:
		if len(a.Ident) > 1 {
			// A variable keeps its meaning wherever the dot points.
			if keys, ok := e.varPath(a.Ident); ok {
				e.value(keys, a.Pos, dot{kind: dotRoot})
			}
		}
	case *parse.ChainNode:
		e.arg(a.Node, d)
	case *parse.PipeNode:
		e.pipe(a, d, false)
	}
}
