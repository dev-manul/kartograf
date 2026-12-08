package envref

import (
	"regexp"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/model"
)

func TestAttach(t *testing.T) {
	src := []byte(`line one
class Config {
  url = read("DATABASE_URL")
  load() {
    return read("API_TOKEN") + read("API_TOKEN")
  }
}
top = read("LOG_LEVEL")
`)
	fi := &model.FileIndex{Symbols: []model.Symbol{
		{FQN: "Config", Kind: model.KindClass, Range: model.Range{StartLine: 2, EndLine: 7}},
		{FQN: "Config.url", Kind: model.KindProperty, Range: model.Range{StartLine: 3, EndLine: 3}},
		{FQN: "Config.load()", Kind: model.KindMethod, Range: model.Range{StartLine: 4, EndLine: 6}},
	}}
	Attach(fi, src, []*regexp.Regexp{regexp.MustCompile(`read\("([A-Z_]+)"\)`)})

	got := map[string]string{}
	for _, r := range fi.Refs {
		if r.Kind != model.EdgeReferences || !r.Resolved {
			t.Errorf("ref %+v", r)
		}
		got[r.To] = r.From
	}
	want := map[string]string{
		"env#DATABASE_URL": "Config.url",    // narrowest declaration
		"env#API_TOKEN":    "Config.load()", // the method, not the class
		"env#LOG_LEVEL":    "",              // file level
	}
	for to, from := range want {
		if f, ok := got[to]; !ok || f != from {
			t.Errorf("%s: from %q (present %v), want %q", to, f, ok, from)
		}
	}
	if len(fi.Refs) != 3 {
		t.Errorf("two reads on one line must be one edge: %d refs", len(fi.Refs))
	}
}
