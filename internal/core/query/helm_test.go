package query

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/config"
	"github.com/dev-manul/kartograf/internal/core/indexer"
	"github.com/dev-manul/kartograf/internal/core/store"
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
