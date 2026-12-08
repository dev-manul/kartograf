// Package sqlref links code to the database tables its SQL names.
//
// A table is shared by every service and language that queries it, so
// it gets a language-neutral FQN (`table#users`, or
// `table#stats.clicks` when the statement qualifies it). SQL written
// in source is found by a text scan: the statement sits in a string
// literal whatever the language, and a parser for every dialect and
// every way of building a string is not worth what it would add.
//
// Only literal table names are seen. A name that is interpolated,
// bound as a parameter or produced by a query builder leaves no edge.
package sqlref

import (
	"bytes"
	"regexp"
	"sort"
	"strings"

	"github.com/dev-manul/kartograf/internal/core/model"
	"github.com/dev-manul/kartograf/internal/lang/envref"
)

// FQN is the symbol a table is known by.
func FQN(name string) string { return "table#" + name }

const (
	ident = `[A-Za-z_][A-Za-z0-9_]*`
	// table is a possibly qualified, possibly quoted name: users,
	// stats.clicks, `users`, "public"."users", [dbo].[users].
	table = "[`\"\\[]?(" + ident + ")[`\"\\]]?(?:\\.[`\"\\[]?(" + ident + ")[`\"\\]]?)?"
)

var (
	// anchor finds where a statement starts. Group 1 is the verb.
	anchor = regexp.MustCompile(`(?i)\b(select|insert\s+(?:ignore\s+)?into|replace\s+into|update|delete\s+from|create\s+table(?:\s+if\s+not\s+exists)?|alter\s+table|truncate\s+table|drop\s+table(?:\s+if\s+exists)?)\b`)
	// direct matches a table right after a verb that names one.
	direct = regexp.MustCompile(`^\s+` + table)
	// updated is the table of an UPDATE: only with SET after it.
	updated = regexp.MustCompile(`(?i)^\s+` + table + `(?:\s+(?:as\s+)?` + ident + `)?\s+set\b`)
	// source finds the tables a SELECT reads.
	source = regexp.MustCompile(`(?i)\b(?:from|join)\s+` + table)
	// cte names a common table expression: WITH name AS (SELECT ...
	cte = regexp.MustCompile(`(?i)\b(` + ident + `)\s+as\s+(?:not\s+materialized\s+|materialized\s+)?\(\s*(?:select|with)\b`)
	// callEnd is a string literal closed together with the call it was
	// passed to: the statement ended there.
	callEnd = regexp.MustCompile("[\"'`]\\s*\\)+[;,]?[ \t]*\r?\n")
	// fromFuncs take FROM as an argument keyword: EXTRACT(HOUR FROM x).
	fromFuncs = regexp.MustCompile(`(?i)(extract|substring|trim|overlay|position)\s*$`)
)

// selectWindow bounds how far after SELECT its FROM and JOINs are
// looked for.
const selectWindow = 2000

// notTables are words that follow FROM, INTO or UPDATE in prose, and
// SQL keywords that can stand where a table would.
var notTables = map[string]bool{
	"the": true, "a": true, "an": true, "this": true, "that": true, "these": true, "those": true,
	"it": true, "its": true, "each": true, "all": true, "any": true, "one": true, "your": true,
	"our": true, "my": true, "their": true, "which": true, "where": true, "here": true,
	"there": true, "and": true, "or": true, "to": true, "of": true, "in": true, "is": true,
	"be": true, "as": true, "select": true, "set": true, "values": true, "lateral": true,
	"unnest": true, "only": true, "table": true, "if": true, "not": true, "exists": true,
	"now": true, "what": true, "another": true, "other": true, "both": true, "being": true,
}

// Attach scans src for SQL statements and adds, per table named in
// them: a `references` edge for a read (FROM, JOIN), a `writes` edge
// for INSERT, UPDATE, DELETE, ALTER, TRUNCATE and DROP, and a
// declaration for CREATE TABLE. Edges start at the innermost function
// or method around the line.
func Attach(fi *model.FileIndex, src []byte) {
	anchors := anchor.FindAllSubmatchIndex(src, -1)
	if len(anchors) == 0 {
		return
	}
	lineStarts := []int{0}
	for i, c := range src {
		if c == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	lineOf := func(off int) int {
		return sort.Search(len(lineStarts), func(i int) bool { return lineStarts[i] > off })
	}
	type key struct {
		name string
		kind model.EdgeKind
		line int
	}
	seen := map[key]bool{}
	declared := map[string]bool{}
	edge := func(name string, kind model.EdgeKind, off int) {
		line := lineOf(off)
		if seen[key{name, kind, line}] {
			return
		}
		seen[key{name, kind, line}] = true
		fi.Refs = append(fi.Refs, model.Ref{
			From:     envref.Enclosing(fi.Symbols, line),
			Kind:     kind,
			To:       FQN(name),
			Resolved: true,
			Line:     line,
		})
	}
	// Names of common table expressions are local to their statement,
	// not tables; one file rarely reuses such a name for a real table.
	local := map[string]bool{}
	for _, m := range cte.FindAllSubmatch(src, -1) {
		local[strings.ToLower(string(m[1]))] = true
	}
	// Declarations are collected first and appended last, so edges of
	// the same file still attach to the code around them, not to the
	// table symbol.
	var tables []model.Symbol

	for i, a := range anchors {
		if commented(src, lineStarts[lineOf(a[0])-1], a[0]) {
			continue
		}
		verb := strings.ToLower(strings.Join(strings.Fields(string(src[a[2]:a[3]])), " "))
		rest := src[a[1]:]
		switch {
		case verb == "select":
			end := len(rest)
			if end > selectWindow {
				end = selectWindow
			}
			// The next statement of another kind ends this one; a
			// nested SELECT is scanned from its own anchor.
			if i+1 < len(anchors) && anchors[i+1][0]-a[1] < end {
				end = anchors[i+1][0] - a[1]
			}
			if cut := bytes.IndexByte(rest[:end], ';'); cut >= 0 {
				end = cut
			}
			if cut := bytes.Index(rest[:end], []byte("\n\n")); cut >= 0 {
				end = cut
			}
			if m := callEnd.FindIndex(rest[:end]); m != nil {
				end = m[0]
			}
			win := rest[:end]
			first := true
			for _, m := range source.FindAllSubmatchIndex(win, -1) {
				if first {
					first = false
					if !selectList(win[:m[0]]) {
						break
					}
				}
				if bound(win, m[0]) || keywordArg(win[:m[0]]) {
					continue
				}
				if name, ok := tableName(win, m, 2); ok && !local[strings.ToLower(name)] {
					edge(name, model.EdgeReferences, a[1]+m[2])
				}
			}
		case verb == "update":
			if m := updated.FindSubmatchIndex(rest[:min(len(rest), 300)]); m != nil {
				if name, ok := tableName(rest, m, 2); ok {
					edge(name, model.EdgeWrites, a[1]+m[2])
				}
			}
		default:
			m := direct.FindSubmatchIndex(rest[:min(len(rest), 300)])
			if m == nil {
				continue
			}
			name, ok := tableName(rest, m, 2)
			if !ok {
				continue
			}
			if strings.HasPrefix(verb, "create") {
				if !declared[name] {
					declared[name] = true
					line := lineOf(a[0])
					short := name
					if dot := strings.LastIndexByte(short, '.'); dot >= 0 {
						short = short[dot+1:]
					}
					tables = append(tables, model.Symbol{
						Kind:      model.KindConstant,
						Name:      short,
						FQN:       FQN(name),
						Range:     model.Range{StartLine: line, StartCol: 1, EndLine: line, EndCol: 1},
						Signature: "CREATE TABLE " + name,
					})
				}
				continue
			}
			edge(name, model.EdgeWrites, a[1]+m[2])
		}
	}
	fi.Symbols = append(fi.Symbols, tables...)
}

// tableName reads the name captured at group g (and the qualified part
// after it) and rejects what cannot be a table: prose words, keywords,
// and a function call such as FROM unnest(...).
func tableName(src []byte, m []int, g int) (string, bool) {
	name := string(src[m[g]:m[g+1]])
	if m[g+2] >= 0 {
		name += "." + string(src[m[g+2]:m[g+3]])
	}
	if notTables[strings.ToLower(name)] || len(name) < 2 {
		return "", false
	}
	if end := m[1]; end < len(src) && src[end] == '(' {
		return "", false
	}
	return name, true
}

// bound reports a placeholder rather than a keyword: `:from`, `$from`,
// `@from`, or a column named `x.from`.
func bound(src []byte, off int) bool {
	return off > 0 && strings.IndexByte(":$@.", src[off-1]) >= 0
}

// keywordArg reports whether the text ends inside the parentheses of a
// function that takes FROM as part of its arguments.
func keywordArg(before []byte) bool {
	depth := 0
	for i := len(before) - 1; i >= 0; i-- {
		switch before[i] {
		case ')':
			depth++
		case '(':
			if depth == 0 {
				return fromFuncs.Match(before[:i])
			}
			depth--
		}
	}
	return false
}

// selectList reports whether the text between SELECT and its first
// FROM can be a column list. It rules out the two common look-alikes:
// an ES import (`import { select } from "x"`) and prose with a
// sentence break in it.
func selectList(gap []byte) bool {
	if len(bytes.TrimSpace(gap)) == 0 {
		return false
	}
	trimmed := bytes.TrimRight(gap, " \t\r\n")
	if bytes.HasSuffix(trimmed, []byte("}")) || bytes.Contains(gap, []byte("import")) {
		return false
	}
	// A brace opens a block (Go's select statement), unless it is a
	// PHP interpolation inside the string.
	for i, c := range gap {
		if c == '{' && (i+1 >= len(gap) || gap[i+1] != '$') {
			return false
		}
	}
	return !bytes.Contains(gap, []byte(". "))
}

// commented reports whether the text from the line start to off opens
// a line comment or continues a block comment.
func commented(src []byte, lineStart, off int) bool {
	head := bytes.TrimLeft(src[lineStart:off], " \t")
	for _, p := range []string{"//", "#", "* ", "/*", "--"} {
		if bytes.HasPrefix(head, []byte(p)) {
			return true
		}
	}
	return false
}
