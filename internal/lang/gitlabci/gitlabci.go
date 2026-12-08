// Package gitlabci is the GitLab CI adapter: the jobs of a pipeline,
// what they extend and need, and the variables they run with.
//
// A pipeline is its entry file (.gitlab-ci.yml) plus the files it
// includes locally; the indexer finds them (ExtractOptions.Pipelines)
// and every job of the pipeline shares one namespace:
//   - job or hidden template: `<pipeline dir>/.gitlab-ci#deploy-api`,
//     a class, so `extends` is a hierarchy edge and class_hierarchy on
//     a template lists the jobs built from it;
//   - job variable: `...#deploy-api.variables.APP`, a member of the job
//     whose signature is the value;
//   - pipeline variable: `...#variables.IMAGE_TAG`.
//
// `needs`, `dependencies`, `!reference` and YAML aliases of another
// job's anchor are references between jobs.
package gitlabci

import (
	"bytes"
	"errors"
	"io"
	"path"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/model"
)

const langID = "gitlab-ci"

const entryFile = ".gitlab-ci.yml"

// Adapter implements lang.Language and lang.Scoped for GitLab CI.
type Adapter struct{}

func New() *Adapter { return &Adapter{} }

// Register installs the adapter into the global registry.
func Register() { lang.Register(New()) }

func (a *Adapter) ID() string           { return langID }
func (a *Adapter) Extensions() []string { return []string{".yml", ".yaml"} }

// Owns reports whether the file is CI configuration: listed by the
// indexer, or the entry file itself when extracted alone.
func (a *Adapter) Owns(p string, opts lang.ExtractOptions) bool {
	if opts.Pipelines != nil {
		_, ok := opts.Pipelines[p]
		return ok
	}
	return path.Base(p) == entryFile
}

// keywords are the top-level keys that configure the pipeline and are
// not jobs.
var keywords = map[string]bool{
	"stages": true, "variables": true, "include": true, "default": true,
	"workflow": true, "image": true, "services": true, "cache": true,
	"before_script": true, "after_script": true, "spec": true,
}

func (a *Adapter) ExtractFile(p string, src []byte, opts lang.ExtractOptions) (*model.FileIndex, error) {
	fi := &model.FileIndex{Path: p, Lang: langID}
	dir, ok := opts.Pipelines[p]
	if !ok {
		dir = path.Dir(p)
	}
	e := &extractor{fi: fi, prefix: entryPrefix(dir), skipRefs: opts.SkipRefs}

	dec := yaml.NewDecoder(bytes.NewReader(src))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fi.HasErrors = true
			break
		}
		if len(doc.Content) == 1 && doc.Content[0].Kind == yaml.MappingNode {
			e.document(doc.Content[0])
		}
	}
	for i := range fi.Symbols {
		fi.Symbols[i].ID = langID + ":" + fi.Symbols[i].FQN
		fi.Symbols[i].Lang = langID
		fi.Symbols[i].File = p
	}
	return fi, nil
}

// entryPrefix is the part of an FQN that names the pipeline.
func entryPrefix(dir string) string {
	if dir == "." || dir == "" {
		return ".gitlab-ci"
	}
	return dir + "/.gitlab-ci"
}

type extractor struct {
	fi       *model.FileIndex
	prefix   string
	skipRefs bool
	anchors  map[*yaml.Node]string // anchored node -> top-level key that holds it
	seen     map[string]bool
}

func (e *extractor) fqn(job string) string { return e.prefix + "#" + job }

func (e *extractor) document(top *yaml.Node) {
	e.anchors = map[*yaml.Node]string{}
	e.seen = map[string]bool{}
	for i := 0; i+1 < len(top.Content); i += 2 {
		if key := top.Content[i]; key.Kind == yaml.ScalarNode {
			collectAnchors(top.Content[i+1], key.Value, e.anchors)
		}
	}
	for i := 0; i+1 < len(top.Content); i += 2 {
		key, val := top.Content[i], top.Content[i+1]
		if key.Kind != yaml.ScalarNode {
			continue
		}
		switch {
		case key.Value == "variables":
			e.variables(val, e.prefix+"#variables.", "")
		case key.Value == "include":
			e.includes(val)
		case keywords[key.Value]:
		default:
			e.job(key, val)
		}
	}
}

func collectAnchors(n *yaml.Node, owner string, into map[*yaml.Node]string) {
	if n.Anchor != "" {
		into[n] = owner
	}
	if n.Kind == yaml.AliasNode {
		return
	}
	for _, c := range n.Content {
		collectAnchors(c, owner, into)
	}
}

// job declares a job, a hidden template (`.name`) or, when the value is
// not a mapping, a snippet kept under a hidden key for anchors and
// !reference.
func (e *extractor) job(key, val *yaml.Node) {
	name := key.Value
	fqn := e.fqn(name)
	sym := model.Symbol{
		Kind:  model.KindClass,
		Name:  shortName(name),
		FQN:   fqn,
		Range: model.Range{StartLine: key.Line, StartCol: key.Column, EndLine: lastLine(val, key.Line), EndCol: 1},
		Doc:   strings.TrimSpace(strings.TrimLeft(key.HeadComment, "# ")),
	}
	if val.Kind != yaml.MappingNode {
		sym.Kind = model.KindConstant
		e.fi.Symbols = append(e.fi.Symbols, sym)
		e.references(val, name, fqn)
		return
	}
	var sig []string
	for i := 0; i+1 < len(val.Content); i += 2 {
		k, v := val.Content[i], val.Content[i+1]
		switch k.Value {
		case "stage":
			if v.Kind == yaml.ScalarNode {
				sig = append(sig, "stage: "+v.Value)
			}
		case "extends":
			for _, parent := range scalars(v) {
				sig = append(sig, "extends: "+parent)
				e.ref(model.EdgeExtends, fqn, e.fqn(parent), k.Line)
			}
		case "needs", "dependencies":
			for _, dep := range needs(v) {
				e.ref(model.EdgeReferences, fqn, e.fqn(dep), k.Line)
			}
		case "trigger":
			sig = append(sig, "trigger")
		}
	}
	sym.Signature = strings.Join(sig, ", ")
	e.fi.Symbols = append(e.fi.Symbols, sym)
	for i := 0; i+1 < len(val.Content); i += 2 {
		if val.Content[i].Value == "variables" {
			e.variables(val.Content[i+1], fqn+".variables.", fqn)
		}
	}
	e.references(val, name, fqn)
}

// variables declares one property per variable; the signature carries
// the value, which is what tells two deploy jobs apart.
func (e *extractor) variables(m *yaml.Node, fqnPrefix, container string) {
	if m.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if k.Kind != yaml.ScalarNode || k.Value == "<<" {
			continue
		}
		sig := k.Value
		switch v.Kind {
		case yaml.ScalarNode:
			sig += ": " + oneLine(v.Value)
		case yaml.MappingNode:
			// The expanded form: {value: ..., description: ...}.
			for j := 0; j+1 < len(v.Content); j += 2 {
				if v.Content[j].Value == "value" {
					sig += ": " + oneLine(v.Content[j+1].Value)
				}
			}
		}
		e.fi.Symbols = append(e.fi.Symbols, model.Symbol{
			Kind:      model.KindProperty,
			Name:      k.Value,
			FQN:       fqnPrefix + k.Value,
			Container: container,
			Range:     model.Range{StartLine: k.Line, StartCol: k.Column, EndLine: lastLine(v, k.Line), EndCol: 1},
			Signature: sig,
		})
	}
}

// references reports what a job borrows from other jobs: `!reference
// [job, key]` tags and aliases of anchors that live under another
// top-level key.
func (e *extractor) references(n *yaml.Node, self, from string) {
	switch {
	case n.Tag == "!reference" && n.Kind == yaml.SequenceNode:
		if len(n.Content) > 0 && n.Content[0].Kind == yaml.ScalarNode {
			if job := n.Content[0].Value; job != self {
				e.ref(model.EdgeReferences, from, e.fqn(job), n.Line)
			}
		}
		return
	case n.Kind == yaml.AliasNode:
		if owner, ok := e.anchors[n.Alias]; ok && owner != self && !keywords[owner] {
			e.ref(model.EdgeReferences, from, e.fqn(owner), n.Line)
		}
		return
	}
	for _, c := range n.Content {
		e.references(c, self, from)
	}
}

func (e *extractor) includes(n *yaml.Node) {
	switch n.Kind {
	case yaml.ScalarNode:
		e.fi.Imports = append(e.fi.Imports, model.Import{Alias: path.Base(n.Value), FQN: n.Value})
	case yaml.SequenceNode:
		for _, c := range n.Content {
			e.includes(c)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			switch k, v := n.Content[i], n.Content[i+1]; k.Value {
			case "local", "component", "template", "remote":
				for _, target := range scalars(v) {
					e.fi.Imports = append(e.fi.Imports, model.Import{Alias: path.Base(target), FQN: target, Kind: k.Value})
				}
			}
		}
	}
}

func (e *extractor) ref(kind model.EdgeKind, from, to string, line int) {
	if e.skipRefs && kind != model.EdgeExtends {
		return
	}
	k := string(kind) + " " + from + " " + to
	if e.seen[k] {
		return
	}
	e.seen[k] = true
	e.fi.Refs = append(e.fi.Refs, model.Ref{From: from, Kind: kind, To: to, Resolved: true, Line: line})
}

// scalars reads a value that is one string or a list of them.
func scalars(n *yaml.Node) []string {
	switch n.Kind {
	case yaml.ScalarNode:
		return []string{n.Value}
	case yaml.SequenceNode:
		var out []string
		for _, c := range n.Content {
			if c.Kind == yaml.ScalarNode {
				out = append(out, c.Value)
			}
		}
		return out
	}
	return nil
}

// needs reads `needs:` items: a job name, or {job: name, ...}. Needs
// that point at another project or pipeline name no local job.
func needs(n *yaml.Node) []string {
	if n.Kind != yaml.SequenceNode {
		return nil
	}
	var out []string
	for _, c := range n.Content {
		switch c.Kind {
		case yaml.ScalarNode:
			out = append(out, c.Value)
		case yaml.MappingNode:
			job, foreign := "", false
			for i := 0; i+1 < len(c.Content); i += 2 {
				switch c.Content[i].Value {
				case "job":
					job = c.Content[i+1].Value
				case "project", "pipeline":
					foreign = true
				}
			}
			if job != "" && !foreign {
				out = append(out, job)
			}
		}
	}
	return out
}

// shortName is the trailing segment a lookup by bare name matches on:
// ".deploy" -> "deploy", "deploy:production" -> "production".
func shortName(job string) string {
	if i := strings.LastIndexAny(job, `\./:#`); i >= 0 && i < len(job)-1 {
		return job[i+1:]
	}
	return job
}

func oneLine(v string) string {
	if i := strings.IndexByte(v, '\n'); i >= 0 {
		v = v[:i] + " …"
	}
	if len(v) > 100 {
		v = v[:100] + "…"
	}
	return v
}

// lastLine is the last source line a node spans.
func lastLine(n *yaml.Node, min int) int {
	end := max(min, n.Line)
	if n.Kind == yaml.ScalarNode && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		end += strings.Count(strings.TrimRight(n.Value, "\n"), "\n") + 1
	}
	if n.Kind == yaml.AliasNode {
		return end
	}
	for _, c := range n.Content {
		end = max(end, lastLine(c, end))
	}
	return end
}
