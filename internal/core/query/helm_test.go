package query

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/config"
	"github.com/dev-manul/kartograf/internal/core/indexer"
	"github.com/dev-manul/kartograf/internal/core/store"
	"github.com/dev-manul/kartograf/internal/lang/golang"
	"github.com/dev-manul/kartograf/internal/lang/helm"
)

// A chart indexed end to end: only chart files are taken in, and the
// graph tools join includes and values reads to their declarations.
func TestHelmChart(t *testing.T) {
	helm.Register()
	root := t.TempDir()
	for rel, content := range map[string]string{
		"api/Chart.yaml": "apiVersion: v2\nname: api\n",
		"api/templates/_helpers.tpl": `{{- define "api.name" -}}
{{ .Chart.Name }}
{{- end }}
{{- define "api.labels" -}}
app: {{ include "api.name" . }}
{{- end }}
`,
		"api/templates/deployment.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  labels: {{ include "api.labels" . }}
spec:
  replicas: {{ .Values.app.replicaCount }}
`,
		"api/values/production.yaml": "app:\n  replicaCount: 3\n",
		"api/values/stagings.yaml":   "app:\n  replicaCount: 1\n",
		// Not part of any chart: must stay out of the index.
		".gitlab-ci.yml":            "stages: [build]\n",
		"docs/values/example.yaml":  "app:\n  replicaCount: 9\n",
		"docs/templates/notes.yaml": "kind: Deployment\n",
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
	stats, err := indexer.Run(indexer.Options{Root: root, Store: s, Cfg: config.Default()})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Indexed != 5 {
		t.Fatalf("want the 5 chart files indexed, got %+v", stats)
	}
	e := New(s, root)

	// A template is found by its name alone, without "()".
	hits, err := e.GetSymbol("api.name")
	if err != nil || len(hits) != 1 || hits[0].FQN != "api.name()" {
		t.Fatalf("GetSymbol(api.name) = %+v, %v", hits, err)
	}
	callers, err := e.Callers("api.name()", 10, EdgeFilter{})
	if err != nil || len(callers) != 1 || callers[0].From != "api.labels()" {
		t.Errorf("Callers(api.name()) = %+v, %v", callers, err)
	}
	levels, _, _, err := e.Impact("api.name()", 3, 10)
	if err != nil || len(levels) != 2 || levels[1].Callers[0].FQN != "api/templates/deployment#Deployment" {
		t.Errorf("Impact(api.name()) = %+v, %v", levels, err)
	}

	// A values key has one declaration per environment and is found by
	// its trailing path.
	hits, err = e.GetSymbol("app.replicaCount")
	if err != nil || len(hits) != 2 || hits[0].FQN != "api#Values.app.replicaCount" {
		t.Fatalf("GetSymbol(app.replicaCount) = %+v, %v", hits, err)
	}
	refs, err := e.References("api#Values.app.replicaCount", 10, EdgeFilter{})
	if err != nil || len(refs) != 1 || refs[0].File != "api/templates/deployment.yaml" || !refs[0].Resolved {
		t.Errorf("References(replicaCount) = %+v, %v", refs, err)
	}
}

// An environment variable joins the chart that sets it to the code
// that reads it, across languages.
func TestEnvAcrossLanguages(t *testing.T) {
	helm.Register()
	golang.Register()
	root := t.TempDir()
	for rel, content := range map[string]string{
		"deploy/api/Chart.yaml":             "apiVersion: v2\nname: api\n",
		"deploy/api/values/production.yaml": "containers:\n  - name: api\n    env:\n      DATABASE_URL: postgres://db/prod\n",
		"deploy/api/values/staging.yaml":    "containers:\n  - name: api\n    env:\n      DATABASE_URL: postgres://db/stage\n",
		"service/go.mod":                    "module service\n",
		"service/db.go":                     "package service\n\nimport \"os\"\n\nfunc connect() string {\n\treturn os.Getenv(\"DATABASE_URL\")\n}\n",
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

	// Found by its bare name: one declaration per file that sets it.
	hits, err := e.GetSymbol("DATABASE_URL")
	if err != nil || len(hits) != 2 || hits[0].FQN != "env#DATABASE_URL" || hits[0].Kind != "constant" {
		t.Fatalf("GetSymbol(DATABASE_URL) = %+v, %v", hits, err)
	}
	refs, err := e.References("env#DATABASE_URL", 10, EdgeFilter{})
	if err != nil || len(refs) != 1 || refs[0].From != "service.connect()" || refs[0].File != "service/db.go" {
		t.Errorf("References(env#DATABASE_URL) = %+v, %v", refs, err)
	}
}
