package query

import "regexp"

// literalValue reads the single string literal a constant is set to,
// from its signature (`const X = "a.b"`, `public const X = 'a.b'`).
var literalValue = regexp.MustCompile("=\\s*([\"'`])([^\"'`]+)([\"'`])\\s*;?\\s*$")

// sameValueMin keeps trivial strings ("id", "GET") from matching half
// the project.
const sameValueMin = 5

// ConstantValue returns the string a constant holds, when its
// declaration sets it to one plain literal of a useful length.
func ConstantValue(signature string) (string, bool) {
	m := literalValue.FindStringSubmatch(signature)
	if m == nil || m[1] != m[3] || len(m[2]) < sameValueMin {
		return "", false
	}
	return m[2], true
}

// SameValue lists other project constants holding the same string as
// the given one. A queue routing key, a topic, a header or an event
// name is declared once per service, in each service's own language;
// the shared value is what ties the publisher's constant to the
// consumer's. Each side's users are then one find_references away.
func (e *Engine) SameValue(h SymbolHit, limit int) ([]SymbolHit, error) {
	if h.Kind != "constant" {
		return nil, nil
	}
	value, ok := ConstantValue(h.Signature)
	if !ok {
		return nil, nil
	}
	rows, err := e.s.DB().Query(`SELECT `+symbolCols+`
		WHERE s.kind = 'constant' AND f.vendor = 0 AND s.signature LIKE ? ESCAPE '!'
		ORDER BY f.path, s.start_line LIMIT 500`, "%"+escapeLike(value)+"%")
	if err != nil {
		return nil, err
	}
	hits, err := scanHits(rows)
	if err != nil {
		return nil, err
	}
	var out []SymbolHit
	for _, c := range hits {
		if c.File == h.File && c.Line == h.Line {
			continue // the constant itself
		}
		if v, ok := ConstantValue(c.Signature); !ok || v != value {
			continue
		}
		c.Doc = ""
		out = append(out, c)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
