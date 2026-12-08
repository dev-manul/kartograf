package query

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/config"
	"github.com/dev-manul/kartograf/internal/core/indexer"
	"github.com/dev-manul/kartograf/internal/core/store"
	"github.com/dev-manul/kartograf/internal/lang/golang"
	"github.com/dev-manul/kartograf/internal/lang/php"
)

func TestProjectMap(t *testing.T) {
	php.Register()
	golang.Register()
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/web.php", "<?php\nRoute::get('/pay', 'Pay');\nclass PayCommand extends Command {}\n$sql = \"SELECT id FROM users\";\n")
	write("cmd/root.go", "package cmd\nimport \"net/http\"\nfunc routes() {\n\thttp.HandleFunc(\"/health\", nil)\n}\nvar c = &cobra.Command{Use: \"reindex\"}\n")
	write("svc/routes.go", `package svc

func routes(r *mux.Router, h http.Handler) {
	r.Methods("GET").Path("/v1/users/{id}").Handler(h)
	r.Methods(http.MethodPost, http.MethodPut).Path("/v1/users").Handler(h)
	r.PathPrefix("/static/").Handler(h)
	mux.Handle("POST /v1/login", h)
	api.Get("/v1/health", h)
	g := e.Group("/admin")
	ua := req.Header.Get("User-Agent")
	v, _ := cache.Get("key")
}
`)
	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := indexer.Run(indexer.Options{Root: root, Store: s, Cfg: config.Default()}); err != nil {
		t.Fatal(err)
	}
	e := New(s, root)
	got, err := e.ProjectMap(50, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Commands) < 2 || len(got.SQL) != 1 {
		t.Fatalf("map = %+v", got)
	}
	routes := map[string]bool{}
	for _, r := range got.Routes {
		routes[r.File+" "+r.Method+" "+r.Path] = true
	}
	want := []string{
		"src/web.php GET /pay",
		"cmd/root.go  /health",
		"svc/routes.go GET /v1/users/{id}",
		"svc/routes.go POST,PUT /v1/users",
		"svc/routes.go  /static/*",
		"svc/routes.go POST /v1/login",
		"svc/routes.go GET /v1/health",
		"svc/routes.go  /admin*",
	}
	for _, w := range want {
		if !routes[w] {
			t.Errorf("route %q missing from %v", w, routes)
		}
	}
	// A getter with a string argument is not a route.
	if len(got.Routes) != len(want) {
		t.Errorf("want %d routes, got %d: %+v", len(want), len(got.Routes), got.Routes)
	}

	// pathPrefix narrows the scan to one project of a workspace.
	got, err = e.ProjectMap(50, "svc/")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Routes) != 6 || len(got.Commands) != 0 || len(got.SQL) != 0 {
		t.Errorf("svc/ only: %+v", got)
	}
}
