package query

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/config"
	"github.com/dev-manul/kartograf/internal/core/indexer"
	"github.com/dev-manul/kartograf/internal/core/store"
	"github.com/dev-manul/kartograf/internal/lang/golang"
)

// Changed lines select the innermost symbols, and the impact of a set
// leaves out callers that are part of the set.
func TestSymbolsTouchedAndImpactOf(t *testing.T) {
	golang.Register()
	root := t.TempDir()
	for rel, content := range map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.22\n",
		"pay/pay.go": `package pay

type Service struct{}

func (s *Service) Charge() int {
	return fee() + 1
}

func fee() int {
	return 2
}

func Handle(s *Service) int {
	return s.Charge()
}
`,
		"pay/pay_test.go": `package pay

import "testing"

func TestHandle(t *testing.T) {
	Handle(&Service{})
}
`,
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := indexer.Run(indexer.Options{Root: root, Store: s, Cfg: config.Default()}); err != nil {
		t.Fatal(err)
	}
	e := New(s, root)

	// Line 6 is inside Charge, line 10 inside fee, line 2 in no symbol.
	hits, err := e.SymbolsTouched("pay/pay.go", []LineSpan{{6, 6}, {10, 10}, {2, 2}})
	if err != nil {
		t.Fatal(err)
	}
	var fqns []string
	for _, h := range hits {
		fqns = append(fqns, h.FQN)
	}
	if len(fqns) != 2 || fqns[0] != "example.com/app/pay.Service.Charge()" || fqns[1] != "example.com/app/pay.fee()" {
		t.Fatalf("touched = %v", fqns)
	}

	// Charge calls fee, but both changed: only Handle is a caller, and
	// the test reaches it one level up.
	levels, tests, _, err := e.ImpactOf(fqns, 3, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(levels) != 1 || len(levels[0].Callers) != 1 || levels[0].Callers[0].FQN != "example.com/app/pay.Handle()" {
		t.Errorf("levels = %+v", levels)
	}
	if len(tests) != 1 || tests[0] != "pay/pay_test.go" {
		t.Errorf("tests = %v", tests)
	}
}

// Constants in two services holding the same string find each other.
func TestSameValue(t *testing.T) {
	golang.Register()
	root := t.TempDir()
	for rel, content := range map[string]string{
		"pub/go.mod":  "module example.com/pub\n\ngo 1.22\n",
		"pub/keys.go": "package pub\n\nconst ClicksKey = \"stats.store.clicks\"\n\nconst Short = \"id\"\n",
		"sub/go.mod":  "module example.com/sub\n\ngo 1.22\n",
		"sub/keys.go": "package sub\n\nconst (\n\tQueue = `stats.store.clicks`\n\tOther = \"stats.store.clicks.v2\"\n\tID    = \"id\"\n)\n",
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := indexer.Run(indexer.Options{Root: root, Store: s, Cfg: config.Default()}); err != nil {
		t.Fatal(err)
	}
	e := New(s, root)

	hits, err := e.GetSymbol("example.com/pub.ClicksKey")
	if err != nil || len(hits) != 1 {
		t.Fatalf("GetSymbol = %+v, %v", hits, err)
	}
	same, err := e.SameValue(hits[0], 10)
	if err != nil || len(same) != 1 || same[0].FQN != "example.com/sub.Queue" {
		t.Errorf("SameValue(ClicksKey) = %+v, %v (signature %q)", same, err, hits[0].Signature)
	}
	// A two-letter value is too common to mean anything.
	hits, _ = e.GetSymbol("example.com/pub.Short")
	if same, _ := e.SameValue(hits[0], 10); len(same) != 0 {
		t.Errorf("SameValue(Short) = %+v", same)
	}
}
