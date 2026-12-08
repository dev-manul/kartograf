package helm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dev-manul/kartograf/internal/core/model"
)

// valuesFQN builds the FQN of a values key from its path.
func valuesFQN(prefix string, keys []string) string {
	return prefix + "#Values." + strings.Join(keys, ".")
}

// extractValues declares one property per mapping key of a values
// file. Sequences are not descended into: their items have no static
// `.Values` path.
func extractValues(fi *model.FileIndex, src []byte, prefix string) {
	dec := yaml.NewDecoder(bytes.NewReader(src))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			fi.HasErrors = true
			return
		}
		if len(doc.Content) == 1 && doc.Content[0].Kind == yaml.MappingNode {
			valuesMap(fi, doc.Content[0], prefix, nil)
		}
	}
}

func valuesMap(fi *model.FileIndex, m *yaml.Node, prefix string, parent []string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		key, val := m.Content[i], m.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Value == "<<" {
			continue
		}
		keys := append(append([]string{}, parent...), key.Value)
		sym := model.Symbol{
			Kind:      model.KindProperty,
			Name:      key.Value,
			FQN:       valuesFQN(prefix, keys),
			Range:     model.Range{StartLine: key.Line, StartCol: key.Column, EndLine: lastLine(val, key.Line), EndCol: 1},
			Signature: valueSignature(key.Value, val),
			Doc:       strings.TrimSpace(strings.TrimLeft(key.HeadComment, "# ")),
		}
		if len(parent) > 0 {
			sym.Container = valuesFQN(prefix, parent)
		}
		fi.Symbols = append(fi.Symbols, sym)
		if val.Kind == yaml.MappingNode {
			valuesMap(fi, val, prefix, keys)
		}
	}
}

func valueSignature(key string, val *yaml.Node) string {
	switch val.Kind {
	case yaml.ScalarNode:
		v := val.Value
		if i := strings.IndexByte(v, '\n'); i >= 0 {
			v = v[:i] + " …"
		}
		if len(v) > 100 {
			v = v[:100] + "…"
		}
		if val.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 {
			v = `"` + v + `"`
		}
		return key + ": " + v
	case yaml.SequenceNode:
		return fmt.Sprintf("%s: [%d items]", key, len(val.Content))
	case yaml.AliasNode:
		return key + ": *" + val.Value
	}
	return ""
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
