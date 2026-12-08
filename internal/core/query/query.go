// Package query is the read side of the index: symbol search, lookups
// and graph traversals used by the MCP tools. All methods are safe for
// concurrent use (SQLite handles reader concurrency).
package query

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/dev-manul/kartograf/internal/core/store"
)

type Engine struct {
	s    *store.Store
	root string // project root, for reading source excerpts
}

func New(s *store.Store, root string) *Engine {
	return &Engine{s: s, root: root}
}

// SymbolHit is one search / lookup result row.
type SymbolHit struct {
	FQN       string `json:"fqn"`
	Kind      string `json:"kind"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	EndLine   int    `json:"endLine,omitempty"`
	Signature string `json:"signature,omitempty"`
	Doc       string `json:"doc,omitempty"`
	Vendor    bool   `json:"vendor,omitempty"`
}

const symbolCols = `s.fqn, s.kind, f.path, s.start_line, s.end_line, s.signature, s.doc, f.vendor
	FROM symbols s JOIN files f ON f.id = s.file_id`

func scanHits(rows *sql.Rows) ([]SymbolHit, error) {
	defer rows.Close()
	var out []SymbolHit
	for rows.Next() {
		var h SymbolHit
		var vendor int
		if err := rows.Scan(&h.FQN, &h.Kind, &h.File, &h.Line, &h.EndLine, &h.Signature, &h.Doc, &vendor); err != nil {
			return nil, err
		}
		h.Vendor = vendor == 1
		h.Doc = docSummary(h.Doc)
		out = append(out, h)
	}
	return out, rows.Err()
}

// docSummary reduces a docblock to its first meaningful line.
func docSummary(doc string) string {
	for _, l := range strings.Split(doc, "\n") {
		l = strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "/*"))
		if l == "" || strings.HasPrefix(l, "@") {
			continue
		}
		return l
	}
	return ""
}

// ftsQuery turns free text into an FTS5 prefix query:
// "user repo" -> `"user"* "repo"*` (implicit AND).
func ftsQuery(q string) string {
	fields := strings.FieldsFunc(q, func(r rune) bool {
		// Split on FTS syntax and PHP separators alike.
		return strings.ContainsRune(` "':\()[]{}<>,;`, r)
	})
	var parts []string
	for _, f := range fields {
		parts = append(parts, `"`+f+`"*`)
	}
	return strings.Join(parts, " ")
}

// SearchSymbols runs a full-text search over names, FQNs and docs.
// kind optionally narrows to one symbol kind, name to an exact symbol
// name. total is the number of matches regardless of limit/offset.
func (e *Engine) SearchSymbols(q, kind, name, pathPrefix string, limit, offset int) (hits []SymbolHit, total int, err error) {
	match := ftsQuery(q)
	if match == "" {
		return nil, 0, fmt.Errorf("empty query")
	}
	filter := ""
	filterArgs := []any{match}
	if kind != "" {
		filter += " AND s.kind = ?"
		filterArgs = append(filterArgs, kind)
	}
	if name != "" {
		filter += " AND s.name = ?"
		filterArgs = append(filterArgs, name)
	}
	if pathPrefix != "" {
		// Narrows a workspace-wide index to one project/directory.
		filter += " AND f.path LIKE ? ESCAPE '!'"
		filterArgs = append(filterArgs, escapeLike(pathPrefix)+"%")
	}

	if err := e.s.DB().QueryRow(`SELECT COUNT(*) FROM symbols s
		JOIN files f ON f.id = s.file_id
		JOIN symbols_fts ON symbols_fts.rowid = s.rowid
		WHERE symbols_fts MATCH ?`+filter, filterArgs...).Scan(&total); err != nil {
		return nil, 0, err
	}

	// Ranking: project code first, then tests, then vendor; FTS rank
	// within each group.
	args := append(filterArgs, limit, offset)
	rows, err := e.s.DB().Query(`SELECT `+symbolCols+`
		JOIN symbols_fts ON symbols_fts.rowid = s.rowid
		WHERE symbols_fts MATCH ?`+filter+`
		ORDER BY f.vendor ASC,
			(f.path LIKE 'tests/%' OR f.path LIKE '%/tests/%' OR f.path LIKE '%/Tests/%') ASC,
			rank LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, 0, err
	}
	hits, err = scanHits(rows)
	return hits, total, err
}

// GetSymbol returns all declarations matching an FQN. When the given
// name has no exact match, it is retried as a suffix (short names like
// "UserService" or "UserService::run()" work).
func (e *Engine) GetSymbol(fqn string) ([]SymbolHit, error) {
	// A callable may be named without its "()": Helm templates have no
	// namespace in front of the name for the suffix lookup to hook on.
	rows, err := e.s.DB().Query(`SELECT `+symbolCols+` WHERE s.fqn IN (?, ?)
		ORDER BY s.fqn != ? LIMIT 20`, fqn, strings.TrimSuffix(fqn, "()")+"()", fqn)
	if err != nil {
		return nil, err
	}
	hits, err := scanHits(rows)
	if err != nil || len(hits) > 0 {
		return hits, err
	}
	// Suffix fallback ("UserService", "UserService::run()"): find by
	// the short symbol name via its index, then narrow to FQNs ending
	// with the requested path — avoids a full LIKE scan. The separator
	// before the suffix is language-specific: PHP "\", Go "." / "/",
	// TS "#" / ".". A function lookup also tries the "()"-suffixed
	// form ("Button" finds "mod#Button()").
	esc := escapeLike(fqn)
	patterns := []string{"%\\" + esc, "%." + esc, "%/" + esc, "%#" + esc}
	if !strings.HasSuffix(fqn, "()") {
		fnEsc := esc + "()"
		patterns = append(patterns, "%\\"+fnEsc, "%."+fnEsc, "%/"+fnEsc, "%#"+fnEsc)
	}
	where := make([]string, len(patterns))
	args := []any{shortName(fqn)}
	for i, p := range patterns {
		where[i] = "s.fqn LIKE ? ESCAPE '!'"
		args = append(args, p)
	}
	rows, err = e.s.DB().Query(`SELECT `+symbolCols+`
		WHERE s.name = ? AND (`+strings.Join(where, " OR ")+`)
		ORDER BY f.vendor ASC LIMIT 20`, args...)
	if err != nil {
		return nil, err
	}
	return scanHits(rows)
}

// shortName extracts the bare symbol name from an FQN-ish string:
// "A\B::bar()" -> "bar", "a/b.C.D()" -> "D", "mod#Button" -> "Button".
func shortName(fqn string) string {
	s := strings.TrimSuffix(fqn, "()")
	if i := strings.LastIndexAny(s, "\\./:#"); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimPrefix(s, "$")
}

func escapeLike(s string) string {
	r := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return r.Replace(s)
}

// Members lists symbols contained in a class-like symbol.
func (e *Engine) Members(containerFQN string) ([]SymbolHit, error) {
	rows, err := e.s.DB().Query(`SELECT `+symbolCols+`
		WHERE s.container = ? ORDER BY s.start_line LIMIT 500`, containerFQN)
	if err != nil {
		return nil, err
	}
	return scanHits(rows)
}

// Source reads a window of the declaration's source text: offset
// lines below the declaration start, at most maxLines lines. The
// truncation marker tells the caller which offset fetches the next
// window, so long bodies are pageable.
func (e *Engine) Source(h SymbolHit, offset, maxLines int) (string, error) {
	data, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(h.File)))
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	start, end := h.Line-1+offset, h.EndLine
	if h.Line-1 < 0 || h.Line-1 >= len(lines) {
		return "", fmt.Errorf("stale index: %s out of range in %s", h.FQN, h.File)
	}
	if start >= end || start >= len(lines) {
		return "", fmt.Errorf("sourceOffset %d is past the end of %s (declaration spans %d lines)", offset, h.FQN, h.EndLine-h.Line+1)
	}
	if end > len(lines) {
		end = len(lines)
	}
	truncated := false
	if end-start > maxLines {
		end = start + maxLines
		truncated = true
	}
	src := strings.Join(lines[start:end], "\n")
	if truncated {
		src += fmt.Sprintf("\n// … truncated at line %d — call again with sourceOffset=%d for the next window …", end, end-h.Line+1)
	}
	return src, nil
}

// EdgeHit is one reference/call-graph result row.
type EdgeHit struct {
	From     string `json:"from"` // "" = file-level code
	Kind     string `json:"kind"`
	To       string `json:"to"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Resolved bool   `json:"resolved"`         // false = heuristic match
	Source   string `json:"source,omitempty"` // "ast" | "phpstan" | "go-types" | ...
}

func scanEdges(rows *sql.Rows) ([]EdgeHit, error) {
	defer rows.Close()
	var out []EdgeHit
	for rows.Next() {
		var h EdgeHit
		var resolved int
		if err := rows.Scan(&h.From, &h.Kind, &h.To, &h.File, &h.Line, &resolved, &h.Source); err != nil {
			return nil, err
		}
		h.Resolved = resolved == 1
		out = append(out, h)
	}
	return out, rows.Err()
}

// all_edges is the union view of AST edges and enrichment (PHPStan /
// go-types) edges; enrichment rows are resolved=1 by definition.
const edgeCols = `e.from_fqn, e.kind, e.to_fqn, e.file, e.line, e.resolved, e.source
	FROM all_edges e`

// EdgeFilter narrows call-graph results by file location.
type EdgeFilter struct {
	PathPrefix   string // root-relative path prefix, e.g. "api/src/"
	ExcludeTests bool
}

func (f EdgeFilter) sql() (cond string, args []any) {
	if f.PathPrefix != "" {
		cond += " AND e.file LIKE ? ESCAPE '!'"
		args = append(args, escapeLike(f.PathPrefix)+"%")
	}
	if f.ExcludeTests {
		cond += ` AND NOT (e.file LIKE 'tests/%' OR e.file LIKE '%/tests/%'
			OR e.file LIKE '%/Tests/%' OR e.file LIKE '%/__tests__/%'
			OR e.file LIKE '%_test.go' OR e.file LIKE '%.test.ts' OR e.file LIKE '%.test.tsx')`
	}
	return cond, args
}

// dedupeEdges collapses duplicates between the AST layer and
// enrichment layers. Rows are pre-sorted resolved-first, so the exact
// edge wins over its heuristic twin.
func dedupeEdges(hits []EdgeHit) []EdgeHit {
	type key struct {
		from, kind, to, file string
		line                 int
	}
	seen := map[key]bool{}
	out := hits[:0]
	for _, h := range hits {
		k := key{h.From, h.Kind, h.To, h.File, h.Line}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, h)
	}
	return out
}

// References returns all edges pointing at the symbol (any kind).
// Names that re-export it through a barrel are included; the reexport
// edges themselves are not.
func (e *Engine) References(fqn string, limit int, f EdgeFilter) ([]EdgeHit, error) {
	targets, aliases, err := e.aliasTargets(fqn)
	if err != nil {
		return nil, err
	}
	cond, condArgs := f.sql()
	var hits []EdgeHit
	for start := 0; start < len(targets); start += 400 {
		chunk := targets[start:min(start+400, len(targets))]
		placeholders := strings.Repeat("?, ", len(chunk)-1) + "?"
		args := make([]any, 0, len(chunk)+len(condArgs))
		for _, c := range chunk {
			args = append(args, c)
		}
		args = append(args, condArgs...)
		rows, err := e.s.DB().Query(`SELECT `+edgeCols+`
			WHERE e.kind != 'reexports' AND e.to_fqn IN (`+placeholders+`)`+cond, args...)
		if err != nil {
			return nil, err
		}
		part, err := scanEdges(rows)
		if err != nil {
			return nil, err
		}
		hits = append(hits, part...)
	}
	for i := range hits {
		applyAlias(&hits[i], fqn, aliases)
	}
	// A read of the enclosing key takes this one with it (a whole
	// config branch passed on or serialized). Such edges keep the key
	// they name and are heuristic: the reader may not use this part.
	outer, err := e.enclosingProperties(fqn)
	if err != nil {
		return nil, err
	}
	if len(outer) > 0 {
		placeholders := strings.Repeat("?, ", len(outer)-1) + "?"
		args := make([]any, 0, len(outer)+len(condArgs))
		for _, o := range outer {
			args = append(args, o)
		}
		args = append(args, condArgs...)
		rows, err := e.s.DB().Query(`SELECT `+edgeCols+`
			WHERE e.kind != 'reexports' AND e.to_fqn IN (`+placeholders+`)`+cond, args...)
		if err != nil {
			return nil, err
		}
		part, err := scanEdges(rows)
		if err != nil {
			return nil, err
		}
		for i := range part {
			part[i].Resolved = false
		}
		hits = append(hits, part...)
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Resolved != hits[j].Resolved {
			return hits[i].Resolved
		}
		if hits[i].File != hits[j].File {
			return hits[i].File < hits[j].File
		}
		return hits[i].Line < hits[j].Line
	})
	hits = dedupeEdges(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// enclosingProperties lists the properties a nested property sits in,
// innermost first: for a config key a.b.c these are a.b and a. Members
// of classes are not nested properties and yield nothing.
func (e *Engine) enclosingProperties(fqn string) ([]string, error) {
	var out []string
	cur := fqn
	for depth := 0; depth < 16; depth++ {
		var kind, container string
		err := e.s.DB().QueryRow(`SELECT kind, container FROM symbols WHERE fqn = ? LIMIT 1`, cur).Scan(&kind, &container)
		if err == sql.ErrNoRows {
			break
		}
		if err != nil {
			return nil, err
		}
		if kind != "property" || container == "" {
			break
		}
		var parentKind string
		err = e.s.DB().QueryRow(`SELECT kind FROM symbols WHERE fqn = ? LIMIT 1`, container).Scan(&parentKind)
		if err == sql.ErrNoRows || parentKind != "property" {
			break
		}
		if err != nil {
			return nil, err
		}
		out = append(out, container)
		cur = container
	}
	return out, nil
}

// Callers returns call edges into a callable. For methods, the class
// hierarchy is taken into account: calls recorded against an ancestor
// or descendant receiver with the same method name are included
// (marked unresolved), since the static receiver type in the source is
// often a supertype of the class that defines the method.
func (e *Engine) Callers(fqn string, limit int, f EdgeFilter) ([]EdgeHit, error) {
	cond, condArgs := f.sql()
	class, member, isMethod := methodSplit(fqn)
	targets, aliases, err := e.aliasTargets(fqn)
	if err != nil {
		return nil, err
	}
	if !isMethod {
		var hits []EdgeHit
		for start := 0; start < len(targets); start += 400 {
			chunk := targets[start:min(start+400, len(targets))]
			placeholders := strings.Repeat("?, ", len(chunk)-1) + "?"
			args := make([]any, 0, len(chunk)+len(condArgs))
			for _, c := range chunk {
				args = append(args, c)
			}
			args = append(args, condArgs...)
			rows, err := e.s.DB().Query(`SELECT `+edgeCols+`
				WHERE e.kind IN ('calls', 'instantiates') AND e.to_fqn IN (`+placeholders+`)`+cond, args...)
			if err != nil {
				return nil, err
			}
			part, err := scanEdges(rows)
			if err != nil {
				return nil, err
			}
			hits = append(hits, part...)
		}
		for i := range hits {
			applyAlias(&hits[i], fqn, aliases)
		}
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].Resolved != hits[j].Resolved {
				return hits[i].Resolved
			}
			if hits[i].File != hits[j].File {
				return hits[i].File < hits[j].File
			}
			return hits[i].Line < hits[j].Line
		})
		hits = dedupeEdges(hits)
		if len(hits) > limit {
			hits = hits[:limit]
		}
		return hits, nil
	}
	// family = the class itself + its ancestors + its descendants.
	// Deliberately NOT descendants-of-ancestors: siblings sharing a
	// base class don't receive each other's calls.
	//
	// Two steps on purpose: the closure itself is fast (indexed
	// joins), but an `IN (SELECT ...)` over the all_edges UNION view
	// defeats predicate pushdown and scans every edge (~250ms on a
	// monolith). A literal IN list keeps the index in play (~ms).
	family, err := e.family(class)
	if err != nil {
		return nil, err
	}
	sep := memberSep(fqn)
	candidates := make([]string, 0, len(family)+len(targets))
	seenCand := map[string]bool{}
	for _, f := range family {
		c := f + sep + member
		if !seenCand[c] {
			seenCand[c] = true
			candidates = append(candidates, c)
		}
	}
	for _, t := range targets {
		if !seenCand[t] {
			seenCand[t] = true
			candidates = append(candidates, t)
		}
	}

	var hits []EdgeHit
	for start := 0; start < len(candidates); start += 400 {
		chunk := candidates[start:min(start+400, len(candidates))]
		placeholders := strings.Repeat("?, ", len(chunk)-1) + "?"
		args := make([]any, 0, len(chunk)+len(condArgs))
		for _, c := range chunk {
			args = append(args, c)
		}
		args = append(args, condArgs...)
		rows, err := e.s.DB().Query(`SELECT `+edgeCols+`
			WHERE e.kind = 'calls' AND e.to_fqn IN (`+placeholders+`)`+cond, args...)
		if err != nil {
			return nil, err
		}
		part, err := scanEdges(rows)
		if err != nil {
			return nil, err
		}
		hits = append(hits, part...)
	}

	// Hierarchy-widened matches are heuristic by construction.
	// A barrel alias is rewritten back to the symbol that was asked
	// about; a named reexport is exact, a star reexport is not.
	for i := range hits {
		if _, ok := aliases[hits[i].To]; ok {
			applyAlias(&hits[i], fqn, aliases)
			continue
		}
		if hits[i].To != fqn {
			hits[i].Resolved = false
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		hi, hj := hits[i], hits[j]
		if (hi.To == fqn) != (hj.To == fqn) {
			return hi.To == fqn
		}
		if hi.Resolved != hj.Resolved {
			return hi.Resolved
		}
		if hi.File != hj.File {
			return hi.File < hj.File
		}
		return hi.Line < hj.Line
	})
	hits = dedupeEdges(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// hierarchyStep expands one BFS frontier in the class hierarchy.
// direction "up" follows from->to (ancestors), "down" to->from
// (descendants). Queries hit edges and ext_edges directly — a
// recursive CTE over the all_edges UNION view cannot use their
// indexes and degrades to full scans per iteration.
func (e *Engine) hierarchyStep(frontier []string, direction string) (map[string]string, error) {
	srcCol, dstCol := "from_fqn", "to_fqn"
	if direction == "down" {
		srcCol, dstCol = "to_fqn", "from_fqn"
	}
	out := map[string]string{} // discovered fqn -> edge kind
	for start := 0; start < len(frontier); start += 400 {
		chunk := frontier[start:min(start+400, len(frontier))]
		placeholders := strings.Repeat("?, ", len(chunk)-1) + "?"
		args := make([]any, 0, len(chunk)*2)
		for _, c := range chunk {
			args = append(args, c)
		}
		for _, c := range chunk {
			args = append(args, c)
		}
		rows, err := e.s.DB().Query(`
			SELECT `+dstCol+`, kind FROM edges
				WHERE kind IN ('extends', 'implements', 'uses_trait') AND `+srcCol+` IN (`+placeholders+`)
			UNION
			SELECT `+dstCol+`, kind FROM ext_edges
				WHERE kind IN ('extends', 'implements', 'uses_trait') AND `+srcCol+` IN (`+placeholders+`)`,
			args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var fqn, kind string
			if err := rows.Scan(&fqn, &kind); err != nil {
				rows.Close()
				return nil, err
			}
			out[fqn] = kind
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// closure BFS-expands from a class in one direction until fixpoint,
// returning discovered fqn -> linking edge kind (start excluded).
func (e *Engine) closure(class, direction string, cap int) (map[string]string, error) {
	seen := map[string]string{}
	frontier := []string{class}
	for len(frontier) > 0 && len(seen) < cap {
		found, err := e.hierarchyStep(frontier, direction)
		if err != nil {
			return nil, err
		}
		frontier = frontier[:0]
		for fqn, kind := range found {
			if fqn == class {
				continue
			}
			if _, ok := seen[fqn]; !ok {
				seen[fqn] = kind
				frontier = append(frontier, fqn)
			}
		}
	}
	return seen, nil
}

// family returns the transitive hierarchy neighborhood of a class:
// itself, its ancestors and its descendants.
func (e *Engine) family(class string) ([]string, error) {
	up, err := e.closure(class, "up", 200)
	if err != nil {
		return nil, err
	}
	down, err := e.closure(class, "down", 2000)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(up)+len(down)+1)
	out = append(out, class)
	for fqn := range up {
		out = append(out, fqn)
	}
	for fqn := range down {
		if _, ok := up[fqn]; !ok {
			out = append(out, fqn)
		}
	}
	return out, nil
}

// methodSplit splits a member FQN into its container and member parts:
// PHP "A\B::bar()" -> ("A\B", "bar()"), Go "pkg.T.M()" -> ("pkg.T",
// "M()"). Not-a-member FQNs (bare classes) return ok=false.
func methodSplit(fqn string) (class, member string, ok bool) {
	if c, m, found := strings.Cut(fqn, "::"); found {
		return c, m, true
	}
	if !strings.HasSuffix(fqn, "()") {
		return "", "", false
	}
	if i := strings.LastIndex(fqn, "."); i >= 0 {
		return fqn[:i], fqn[i+1:], true
	}
	return "", "", false
}

// memberSep is the container/member separator used in the FQN dialect.
func memberSep(fqn string) string {
	if strings.Contains(fqn, "::") {
		return "::"
	}
	return "."
}

// Callees returns outgoing calls/instantiations of a symbol.
func (e *Engine) Callees(fqn string, limit int, f EdgeFilter) ([]EdgeHit, error) {
	cond, condArgs := f.sql()
	args := append([]any{fqn}, condArgs...)
	args = append(args, limit)
	rows, err := e.s.DB().Query(`SELECT `+edgeCols+`
		WHERE e.from_fqn = ? AND e.kind IN ('calls', 'instantiates')`+cond+`
		ORDER BY e.resolved DESC, e.line LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	hits, err := scanEdges(rows)
	if err != nil {
		return nil, err
	}
	for i := range hits {
		c, exact, err := e.canonical(hits[i].To)
		if err != nil {
			return nil, err
		}
		if c != hits[i].To {
			hits[i].To = c
			if exact {
				hits[i].Resolved = true
			}
		}
	}
	return dedupeEdges(hits), nil
}

// Relative is one hierarchy neighbor.
type Relative struct {
	FQN  string `json:"fqn"`
	Kind string `json:"kind"` // edge kind linking it to the queried class
}

// Hierarchy returns supertypes and subtypes of a class-like symbol,
// each transitively closed.
func (e *Engine) Hierarchy(fqn string) (ancestors, descendants []Relative, err error) {
	toRelatives := func(m map[string]string) []Relative {
		out := make([]Relative, 0, len(m))
		for f, kind := range m {
			out = append(out, Relative{FQN: f, Kind: kind})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].FQN < out[j].FQN })
		return out
	}
	up, err := e.closure(fqn, "up", 200)
	if err != nil {
		return nil, nil, err
	}
	down, err := e.closure(fqn, "down", 2000)
	if err != nil {
		return nil, nil, err
	}
	return toRelatives(up), toRelatives(down), nil
}

// SymbolsByNames returns project (non-vendor, non-test) symbols whose
// short name exactly matches any of names. Used by the prompt hook, so
// it must stay cheap: one indexed IN query.
func (e *Engine) SymbolsByNames(names []string, limit int) ([]SymbolHit, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if len(names) > 50 {
		names = names[:50]
	}
	placeholders := strings.Repeat("?, ", len(names)-1) + "?"
	args := make([]any, len(names), len(names)+1)
	for i, n := range names {
		args[i] = n
	}
	args = append(args, limit)
	rows, err := e.s.DB().Query(`SELECT `+symbolCols+`
		WHERE s.name IN (`+placeholders+`) AND f.vendor = 0
			AND NOT (f.path LIKE 'tests/%' OR f.path LIKE '%/tests/%' OR f.path LIKE '%/Tests/%')
		ORDER BY s.kind IN ('class', 'interface', 'trait', 'enum') DESC, s.fqn
		LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	return scanHits(rows)
}

// ReferencesCount counts all edges pointing at a symbol.
func (e *Engine) ReferencesCount(fqn string) (int, error) {
	targets, _, err := e.aliasTargets(fqn)
	if err != nil {
		return 0, err
	}
	placeholders := strings.Repeat("?, ", len(targets)-1) + "?"
	args := make([]any, len(targets))
	for i, t := range targets {
		args[i] = t
	}
	var n int
	err = e.s.DB().QueryRow(`SELECT COUNT(*) FROM all_edges WHERE kind != 'reexports' AND to_fqn IN (`+placeholders+`)`, args...).Scan(&n)
	return n, err
}

// ImpactCaller is one symbol reached while walking the caller graph.
type ImpactCaller struct {
	FQN  string `json:"fqn"`
	File string `json:"file"`
	Line int    `json:"line"`
}

// ImpactLevel groups callers by their distance from the changed symbol.
type ImpactLevel struct {
	Depth   int            `json:"depth"`
	Callers []ImpactCaller `json:"callers"`
}

// Impact walks the caller graph up to maxDepth levels (callers, then
// callers of callers, ...) and separates test locations — an
// approximation of the blast radius of changing the symbol. Direct
// to_fqn matches only; hierarchy-widened calls are not followed, so
// treat the result as a lower bound.
func (e *Engine) Impact(fqn string, maxDepth, perLevel int) (levels []ImpactLevel, testFiles []string, truncated bool, err error) {
	return e.ImpactOf([]string{fqn}, maxDepth, perLevel)
}

// ImpactOf is Impact for a set of changed symbols at once: callers
// that are themselves in the set are not reported, and a caller shared
// by several of them appears once, at its nearest distance.
func (e *Engine) ImpactOf(fqns []string, maxDepth, perLevel int) (levels []ImpactLevel, testFiles []string, truncated bool, err error) {
	seen := map[string]bool{}
	testSeen := map[string]bool{}
	var frontier []string
	for _, fqn := range fqns {
		if !seen[fqn] {
			seen[fqn] = true
			frontier = append(frontier, fqn)
		}
	}
	for _, fqn := range fqns {
		aliases, err := e.aliasesOf(fqn)
		if err != nil {
			return nil, nil, false, err
		}
		for a := range aliases {
			if !seen[a] {
				seen[a] = true
				frontier = append(frontier, a)
			}
		}
	}

	for depth := 1; depth <= maxDepth && len(frontier) > 0; depth++ {
		var level ImpactLevel
		level.Depth = depth
		next := []string{}
		for start := 0; start < len(frontier); start += 400 {
			chunk := frontier[start:min(start+400, len(frontier))]
			placeholders := strings.Repeat("?, ", len(chunk)-1) + "?"
			args := make([]any, len(chunk))
			for i, c := range chunk {
				args[i] = c
			}
			rows, qerr := e.s.DB().Query(`SELECT DISTINCT e.from_fqn, e.file, MIN(e.line)
				FROM all_edges e
				WHERE e.kind IN ('calls', 'instantiates') AND e.from_fqn != '' AND e.to_fqn IN (`+placeholders+`)
				GROUP BY e.from_fqn, e.file`, args...)
			if qerr != nil {
				return nil, nil, false, qerr
			}
			for rows.Next() {
				var c ImpactCaller
				if err := rows.Scan(&c.FQN, &c.File, &c.Line); err != nil {
					rows.Close()
					return nil, nil, false, err
				}
				if isTestPath(c.File) {
					if !testSeen[c.File] {
						testSeen[c.File] = true
						testFiles = append(testFiles, c.File)
					}
					continue
				}
				if seen[c.FQN] {
					continue
				}
				seen[c.FQN] = true
				if len(level.Callers) >= perLevel {
					truncated = true
					continue
				}
				level.Callers = append(level.Callers, c)
				next = append(next, c.FQN)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, nil, false, err
			}
			rows.Close()
		}
		if len(level.Callers) > 0 {
			sort.Slice(level.Callers, func(i, j int) bool { return level.Callers[i].FQN < level.Callers[j].FQN })
			levels = append(levels, level)
		}
		frontier = next
	}
	sort.Strings(testFiles)
	return levels, testFiles, truncated, nil
}

func isTestPath(p string) bool {
	return strings.HasPrefix(p, "tests/") || strings.Contains(p, "/tests/") ||
		strings.Contains(p, "/Tests/") || strings.Contains(p, "/__tests__/") ||
		strings.HasSuffix(p, "_test.go") || strings.Contains(p, ".test.")
}

// TestFilesReferencing lists test files that hold any edge pointing
// at one of the given FQNs — the fallback signal for impact when no
// call edges originate from tests (test code sits outside the
// type-inference pass and mocks defeat AST resolution).
func (e *Engine) TestFilesReferencing(fqns []string, limit int) ([]string, error) {
	if len(fqns) == 0 {
		return nil, nil
	}
	placeholders := strings.Repeat("?, ", len(fqns)-1) + "?"
	args := make([]any, len(fqns), len(fqns)+1)
	for i, f := range fqns {
		args[i] = f
	}
	args = append(args, limit)
	rows, err := e.s.DB().Query(`SELECT DISTINCT e.file FROM all_edges e
		WHERE e.to_fqn IN (`+placeholders+`)
			AND (e.file LIKE 'tests/%' OR e.file LIKE '%/tests/%' OR e.file LIKE '%/Tests/%'
				OR e.file LIKE '%/__tests__/%' OR e.file LIKE '%_test.go' OR e.file LIKE '%.test.%')
		ORDER BY e.file LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// LineSpan is an inclusive line range of a file.
type LineSpan struct {
	Start, End int
}

// SymbolsTouched returns the symbols of a file that the given line
// ranges fall in: for each range the innermost symbols overlapping it
// (a method rather than its class). A range outside every symbol —
// imports, top-level statements — yields nothing.
func (e *Engine) SymbolsTouched(path string, spans []LineSpan) ([]SymbolHit, error) {
	syms, err := e.FileOutline(path)
	if err != nil || len(syms) == 0 {
		return nil, err
	}
	picked := map[int]bool{}
	for _, sp := range spans {
		var over []int
		for i, s := range syms {
			end := max(s.EndLine, s.Line)
			if s.Line <= sp.End && end >= sp.Start {
				over = append(over, i)
			}
		}
		// Keep a symbol unless another overlapping one sits inside it.
		for _, i := range over {
			inner := false
			for _, j := range over {
				if i == j {
					continue
				}
				a, b := syms[i], syms[j]
				aEnd, bEnd := max(a.EndLine, a.Line), max(b.EndLine, b.Line)
				if b.Line >= a.Line && bEnd <= aEnd && (bEnd-b.Line) < (aEnd-a.Line) {
					inner = true
					break
				}
			}
			if !inner {
				picked[i] = true
			}
		}
	}
	var out []SymbolHit
	for i, s := range syms {
		if picked[i] {
			out = append(out, s)
		}
	}
	return out, nil
}

// FileOutline lists all symbols declared in a file.
func (e *Engine) FileOutline(path string) ([]SymbolHit, error) {
	rows, err := e.s.DB().Query(`SELECT `+symbolCols+`
		WHERE f.path = ? ORDER BY s.start_line LIMIT 1000`, path)
	if err != nil {
		return nil, err
	}
	return scanHits(rows)
}

// CodeMatch is one line-level hit of a full-text code search.
type CodeMatch struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// SearchCode scans the contents of indexed project files (non-vendor)
// for a literal substring or regex — the complement to SearchSymbols
// for things that live in string literals (metric ids, SQL aliases,
// config keys). Literal search is case-insensitive.
func (e *Engine) SearchCode(pattern string, isRegex bool, pathPrefix string, limit int) ([]CodeMatch, bool, error) {
	paths, err := e.s.ProjectPaths(pathPrefix)
	if err != nil {
		return nil, false, err
	}
	var match func(line string) bool
	if isRegex {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, false, fmt.Errorf("bad regex: %w", err)
		}
		match = re.MatchString
	} else {
		needle := strings.ToLower(pattern)
		match = func(line string) bool { return strings.Contains(strings.ToLower(line), needle) }
	}

	type job struct{ path string }
	jobs := make(chan string)
	var mu sync.Mutex
	var out []CodeMatch
	var stop atomic.Bool

	var wg sync.WaitGroup
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range jobs {
				if stop.Load() {
					continue
				}
				data, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(path)))
				if err != nil {
					continue
				}
				for i, line := range strings.Split(string(data), "\n") {
					if !match(line) {
						continue
					}
					text := strings.TrimSpace(line)
					if len(text) > 200 {
						text = text[:200] + "…"
					}
					mu.Lock()
					if len(out) <= limit {
						out = append(out, CodeMatch{File: path, Line: i + 1, Text: text})
					}
					full := len(out) > limit
					mu.Unlock()
					if full {
						stop.Store(true)
						break
					}
				}
			}
		}()
	}
	for _, p := range paths {
		if stop.Load() {
			break
		}
		jobs <- p
	}
	close(jobs)
	wg.Wait()

	truncated := len(out) > limit
	if truncated {
		out = out[:limit]
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out, truncated, nil
}
