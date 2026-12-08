// Package envref links code to the environment variables it reads.
//
// An environment variable is the one name a deployment and the code it
// configures share across languages, so it gets a language-neutral FQN
// (`env#DATABASE_URL`). Adapters for code report reads as references
// to it; the Helm adapter declares it where a chart sets the value.
package envref

import (
	"regexp"
	"sort"

	"github.com/dev-manul/kartograf/internal/core/model"
)

// FQN is the symbol an environment variable is known by.
func FQN(name string) string { return "env#" + name }

// Attach adds a `references` edge for every variable name the patterns
// capture in src. Each pattern has one capture group: the name. The
// edge starts at the innermost function or method around the line; a
// read outside any of them (a config file, a struct tag) starts at the
// enclosing declaration, or at file level.
//
// This is a text scan on purpose: the name sits in a string literal or
// a tag next to a fixed call, the same in every grammar version.
func Attach(fi *model.FileIndex, src []byte, patterns []*regexp.Regexp) {
	type key struct {
		name string
		line int
	}
	seen := map[key]bool{}
	var lineStarts []int
	for _, re := range patterns {
		for _, m := range re.FindAllSubmatchIndex(src, -1) {
			if len(m) < 4 || m[2] < 0 {
				continue
			}
			if lineStarts == nil {
				lineStarts = []int{0}
				for i, c := range src {
					if c == '\n' {
						lineStarts = append(lineStarts, i+1)
					}
				}
			}
			name := string(src[m[2]:m[3]])
			line := sort.Search(len(lineStarts), func(i int) bool { return lineStarts[i] > m[2] })
			if seen[key{name, line}] {
				continue
			}
			seen[key{name, line}] = true
			fi.Refs = append(fi.Refs, model.Ref{
				From:     Enclosing(fi.Symbols, line),
				Kind:     model.EdgeReferences,
				To:       FQN(name),
				Resolved: true,
				Line:     line,
			})
		}
	}
}

// Enclosing returns the FQN of the narrowest callable around line, or
// of the narrowest declaration of any kind when no callable holds it.
func Enclosing(symbols []model.Symbol, line int) string {
	best, bestSpan, bestCallable := "", 0, false
	for _, s := range symbols {
		if line < s.Range.StartLine || line > s.Range.EndLine {
			continue
		}
		callable := s.Kind == model.KindFunction || s.Kind == model.KindMethod
		span := s.Range.EndLine - s.Range.StartLine
		if best == "" || (callable && !bestCallable) || (callable == bestCallable && span < bestSpan) {
			best, bestSpan, bestCallable = s.FQN, span, callable
		}
	}
	return best
}
