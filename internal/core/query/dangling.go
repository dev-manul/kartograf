package query

import (
	"sort"
	"strings"
)

// Dangling is what does not line up under an FQN prefix: names that
// are referenced but declared nowhere, and declarations nothing refers
// to. For a chart (`api#Values.`) these are keys templates read that
// no values file sets, and keys set that no template reads; for
// `env#`, variables read but never set by a chart, and the reverse.
type Dangling struct {
	Missing      []EdgeHit   `json:"missing"`
	Unused       []SymbolHit `json:"unused"`
	MissingTotal int         `json:"missingTotal"`
	UnusedTotal  int         `json:"unusedTotal"`
}

// danglingCap bounds how much of the index one call reads.
const danglingCap = 50000

// Dangling compares declarations and exact references under prefix.
//
// A declaration counts as used when it, a property enclosing it, or
// anything nested in it is referenced — a config branch read whole
// uses its keys, and a key read uses the branch. Of a whole unused
// branch only the top is reported. Heuristic references are ignored
// on the missing side: a guess is not evidence of a missing name.
func (e *Engine) Dangling(prefix string, limit int) (Dangling, error) {
	out := Dangling{Missing: []EdgeHit{}, Unused: []SymbolHit{}}
	like := escapeLike(prefix) + "%"

	rows, err := e.s.DB().Query(`SELECT `+symbolCols+`
		WHERE s.fqn LIKE ? ESCAPE '!' AND f.vendor = 0 ORDER BY f.path, s.start_line LIMIT ?`, like, danglingCap)
	if err != nil {
		return out, err
	}
	decls, err := scanHits(rows)
	if err != nil {
		return out, err
	}
	containers := map[string]string{}
	crows, err := e.s.DB().Query(`SELECT fqn, container FROM symbols WHERE fqn LIKE ? ESCAPE '!' AND container != '' LIMIT ?`, like, danglingCap)
	if err != nil {
		return out, err
	}
	for crows.Next() {
		var fqn, c string
		if err := crows.Scan(&fqn, &c); err != nil {
			crows.Close()
			return out, err
		}
		containers[fqn] = c
	}
	crows.Close()

	erows, err := e.s.DB().Query(`SELECT `+edgeCols+`
		WHERE e.to_fqn LIKE ? ESCAPE '!' AND e.kind != 'reexports' ORDER BY e.file, e.line LIMIT ?`, like, danglingCap)
	if err != nil {
		return out, err
	}
	edges, err := scanEdges(erows)
	if err != nil {
		return out, err
	}

	declared := map[string]bool{}
	for _, d := range decls {
		declared[d.FQN] = true
	}
	// direct holds the referenced names; used adds the properties
	// around each of them (a key read uses its branch).
	direct := map[string]bool{}
	used := map[string]bool{}
	seenMissing := map[string]bool{}
	for _, ed := range edges {
		direct[ed.To] = true
		for cur := ed.To; cur != "" && !used[cur]; cur = containers[cur] {
			used[cur] = true
		}
		if ed.Resolved && !declared[ed.To] && !seenMissing[ed.To] {
			seenMissing[ed.To] = true
			out.MissingTotal++
			if len(out.Missing) < limit {
				out.Missing = append(out.Missing, ed)
			}
		}
	}
	// readWhole reports a reference to a property enclosing the name:
	// the branch was taken as a whole, this key with it.
	readWhole := func(fqn string) bool {
		for cur := containers[fqn]; cur != ""; cur = containers[cur] {
			if direct[cur] {
				return true
			}
		}
		return false
	}
	// Without containers (flat names, or dotted paths declared flat) a
	// referenced name still vouches for the dotted prefixes it extends.
	usedNames := make([]string, 0, len(used))
	for name := range used {
		usedNames = append(usedNames, name)
	}
	sort.Strings(usedNames)
	hasUsedBelow := func(fqn string) bool {
		i := sort.SearchStrings(usedNames, fqn+".")
		return i < len(usedNames) && strings.HasPrefix(usedNames[i], fqn+".")
	}

	reported := map[string]bool{}
	for _, d := range decls {
		if used[d.FQN] || hasUsedBelow(d.FQN) || readWhole(d.FQN) || reported[d.FQN] {
			continue
		}
		if c := containers[d.FQN]; c != "" && declared[c] && !used[c] && !hasUsedBelow(c) {
			continue // the enclosing branch is reported instead
		}
		reported[d.FQN] = true
		out.UnusedTotal++
		if len(out.Unused) < limit {
			out.Unused = append(out.Unused, d)
		}
	}
	return out, nil
}
