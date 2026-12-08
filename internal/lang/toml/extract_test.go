package toml

import (
	"os"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/model"
)

func TestConfig(t *testing.T) {
	src, err := os.ReadFile("testdata/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := New().ExtractFile("svc/config/config.toml", src, lang.ExtractOptions{})
	if err != nil {
		t.Fatal(err)
	}
	const p = "svc/config/config#"
	syms := map[string]model.Symbol{}
	for _, s := range fi.Symbols {
		syms[s.FQN] = s
	}
	// A value that is not valid TOML before expansion is still a key.
	if s := syms[p+"nats.Addr"]; s.Kind != model.KindProperty || s.Name != "Addr" || s.Signature != "Addr = ${NATS_SERVERS:-['nats://nats:4222']}" {
		t.Errorf("nats.Addr: %+v", s)
	}
	if s := syms[p+"Environment"]; s.Range.StartLine != 2 || s.Range.EndLine != 2 {
		t.Errorf("Environment: %+v", s)
	}
	// A multi-line value belongs to its key.
	if s := syms[p+"nats.Subjects"]; s.Range.StartLine != 8 || s.Range.EndLine != 11 {
		t.Errorf("nats.Subjects range: %+v", s.Range)
	}
	if _, ok := syms[p+"storage.buckets.name"]; !ok {
		t.Errorf("array-of-tables key missing: %v", syms)
	}
	if s := syms[p+"storage.buckets.quoted.key"]; s.Name != "key" {
		t.Errorf("quoted key: %+v", s)
	}
	if len(fi.Symbols) != 7 {
		t.Errorf("want 7 keys, got %d", len(fi.Symbols))
	}

	got := map[string]bool{}
	for _, r := range fi.Refs {
		if r.Kind != model.EdgeReferences {
			t.Errorf("ref %+v", r)
		}
		got[r.From+" -> "+r.To] = true
	}
	for _, edge := range []string{
		p + "Environment -> env#APP_ENV",
		p + "RateLimit -> env#RATE_LIMIT",
		p + "nats.Addr -> env#NATS_SERVERS",
		p + "nats.Username -> env#NATS_USERNAME",
		p + "nats.Subjects -> env#APP_ENV", // inside the multi-line value
	} {
		if !got[edge] {
			t.Errorf("edge %q missing from %v", edge, got)
		}
	}
	if len(got) != 5 {
		t.Errorf("want 5 edges, got %v", got)
	}

	// Vendor files keep their keys and drop the references.
	fi, _ = New().ExtractFile("vendor/x/config.toml", src, lang.ExtractOptions{SkipRefs: true})
	if len(fi.Symbols) != 7 || len(fi.Refs) != 0 {
		t.Errorf("vendor: %d symbols, %d refs", len(fi.Symbols), len(fi.Refs))
	}
}
