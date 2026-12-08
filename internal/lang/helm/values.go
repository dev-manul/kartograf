package helm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dev-manul/kartograf/internal/core/model"
	"github.com/dev-manul/kartograf/internal/lang/envref"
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
		valuesEnv(fi, &doc)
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

// envKey matches the keys charts keep container environment under.
var envKey = regexp.MustCompile(`(?i)^(extra)?env(s|vars|ironment)?$`)

// envName is the shape of an environment variable name. Requiring
// upper case keeps ordinary lower-case keys of the same maps out.
var envName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// valuesEnv declares the environment variables a values file sets,
// wherever the `env:` block sits — including inside list items, which
// have no `.Values` path of their own. Both shapes are read: a map of
// NAME: value and a list of {name, value}.
func valuesEnv(fi *model.FileIndex, n *yaml.Node) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, val := n.Content[i], n.Content[i+1]
			if key.Kind != yaml.ScalarNode || !envKey.MatchString(key.Value) {
				continue
			}
			switch val.Kind {
			case yaml.MappingNode:
				for j := 0; j+1 < len(val.Content); j += 2 {
					declareEnv(fi, val.Content[j], val.Content[j+1])
				}
			case yaml.SequenceNode:
				for _, item := range val.Content {
					if item.Kind != yaml.MappingNode {
						continue
					}
					var name, value *yaml.Node
					for j := 0; j+1 < len(item.Content); j += 2 {
						switch item.Content[j].Value {
						case "name":
							name = item.Content[j+1]
						case "value":
							value = item.Content[j+1]
						}
					}
					if name != nil {
						declareEnv(fi, name, value)
					}
				}
			}
		}
	}
	if n.Kind != yaml.AliasNode {
		for _, c := range n.Content {
			valuesEnv(fi, c)
		}
	}
}

func declareEnv(fi *model.FileIndex, name, value *yaml.Node) {
	if name.Kind != yaml.ScalarNode || !envName.MatchString(name.Value) {
		return
	}
	sig := name.Value
	if value != nil {
		if s := valueSignature(name.Value, value); s != "" {
			sig = s
		}
	}
	end := name.Line
	if value != nil {
		end = lastLine(value, end)
	}
	fi.Symbols = append(fi.Symbols, model.Symbol{
		Kind:      model.KindConstant,
		Name:      name.Value,
		FQN:       envref.FQN(name.Value),
		Range:     model.Range{StartLine: name.Line, StartCol: name.Column, EndLine: end, EndCol: 1},
		Signature: sig,
	})
}
