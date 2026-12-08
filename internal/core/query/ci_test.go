package query

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/config"
	"github.com/dev-manul/kartograf/internal/core/indexer"
	"github.com/dev-manul/kartograf/internal/core/store"
	"github.com/dev-manul/kartograf/internal/lang/gitlabci"
	"github.com/dev-manul/kartograf/internal/lang/helm"
)

// A pipeline indexed end to end: its files are found through local
// includes (a glob, and an include of an include), a template knows
// the jobs built from it, and a job lists the variables it runs with.
func TestPipeline(t *testing.T) {
	helm.Register()
	gitlabci.Register()
	root := t.TempDir()
	for rel, content := range map[string]string{
		"web/.gitlab-ci.yml":        "include:\n  - local: /ci/jobs/*.yml\n\nbuild:\n  stage: build\n  script: [make]\n",
		"web/ci/jobs/deploy.yml":    "include: ci/templates/base.yml\n\ndeploy:api:\n  extends: .deploy\n  needs: [build]\n  variables:\n    APP: api\n\ndeploy:worker:\n  extends: .deploy\n  variables:\n    APP: worker\n",
		"web/ci/templates/base.yml": ".deploy:\n  stage: deploy\n  script: [./deploy.sh]\n",
		// YAML the pipeline does not include, and a chart next to it.
		"web/ci/unused/extra.yml":       "job:\n  script: [true]\n",
		"web/docker-compose.yml":        "services: {}\n",
		"web/chart/Chart.yaml":          "apiVersion: v2\nname: api\n",
		"web/chart/values/staging.yaml": "replicas: 1\n",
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
	if stats.Indexed != 5 { // 3 pipeline files + 2 chart files
		t.Fatalf("indexed %+v", stats)
	}
	var ci int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM files WHERE lang = 'gitlab-ci'`).Scan(&ci); err != nil || ci != 3 {
		t.Fatalf("pipeline files = %d, %v", ci, err)
	}
	e := New(s, root)

	// Found by the bare job name, and by the name without its dot.
	for _, name := range []string{"deploy:api", ".deploy", "deploy"} {
		if hits, err := e.GetSymbol(name); err != nil || len(hits) != 1 {
			t.Errorf("GetSymbol(%q) = %+v, %v", name, hits, err)
		}
	}
	_, down, err := e.Hierarchy("web/.gitlab-ci#.deploy")
	if err != nil || len(down) != 2 || down[0].FQN != "web/.gitlab-ci#deploy:api" || down[1].FQN != "web/.gitlab-ci#deploy:worker" {
		t.Errorf("jobs built from .deploy = %+v, %v", down, err)
	}
	members, err := e.Members("web/.gitlab-ci#deploy:worker")
	if err != nil || len(members) != 1 || members[0].Signature != "APP: worker" {
		t.Errorf("variables of deploy:worker = %+v, %v", members, err)
	}
	refs, err := e.References("web/.gitlab-ci#build", 10, EdgeFilter{})
	if err != nil || len(refs) != 1 || refs[0].From != "web/.gitlab-ci#deploy:api" {
		t.Errorf("who needs build = %+v, %v", refs, err)
	}
}
