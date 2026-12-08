package gitlabci

import (
	"os"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/model"
)

// The fixture pipeline is extracted as if its repository lived at
// "web" under the indexed root.
var pipelines = map[string]string{
	"web/.gitlab-ci.yml":     "web",
	"web/ci/jobs/deploy.yml": "web",
}

func extract(t *testing.T, rel string) *model.FileIndex {
	t.Helper()
	src, err := os.ReadFile("testdata/ci/" + rel)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := New().ExtractFile("web/"+rel, src, lang.ExtractOptions{Pipelines: pipelines})
	if err != nil {
		t.Fatal(err)
	}
	if fi.HasErrors {
		t.Errorf("%s: unexpected parse errors", rel)
	}
	return fi
}

func TestOwns(t *testing.T) {
	a := New()
	opts := lang.ExtractOptions{Pipelines: pipelines}
	for p, want := range map[string]bool{
		"web/.gitlab-ci.yml":     true,
		"web/ci/jobs/deploy.yml": true,
		"web/docker-compose.yml": false,
		"web/ci/other.yml":       false,
	} {
		if got := a.Owns(p, opts); got != want {
			t.Errorf("Owns(%s) = %v, want %v", p, got, want)
		}
	}
	// Extracted alone, only the entry file is known to be CI.
	if !a.Owns("x/.gitlab-ci.yml", lang.ExtractOptions{}) || a.Owns("x/deploy.yml", lang.ExtractOptions{}) {
		t.Error("without a pipeline map only .gitlab-ci.yml is CI")
	}
}

func TestEntryFile(t *testing.T) {
	fi := extract(t, ".gitlab-ci.yml")
	syms := map[string]model.Symbol{}
	for _, s := range fi.Symbols {
		syms[s.FQN] = s
	}
	const p = "web/.gitlab-ci#"
	if s := syms[p+"build"]; s.Kind != model.KindClass || s.Signature != "stage: build" || s.Range.StartLine != 18 || s.Range.EndLine != 22 {
		t.Errorf("build: %+v", s)
	}
	// A hidden key that holds a snippet, not a job.
	if s := syms[p+".notify"]; s.Kind != model.KindConstant || s.Name != "notify" {
		t.Errorf(".notify: %+v", s)
	}
	if s := syms[p+"variables.IMAGE_TAG"]; s.Kind != model.KindProperty || s.Signature != "IMAGE_TAG: $CI_COMMIT_SHORT_SHA" {
		t.Errorf("IMAGE_TAG: %+v", s)
	}
	if s := syms[p+"variables.REGION"]; s.Signature != "REGION: eu" {
		t.Errorf("REGION (expanded form): %+v", s)
	}
	for _, kw := range []string{"stages", "variables", "include"} {
		if _, ok := syms[p+kw]; ok {
			t.Errorf("keyword %q declared as a job", kw)
		}
	}
	// An alias of an anchor kept under another key borrows from it.
	if len(fi.Refs) != 1 || fi.Refs[0].From != p+"build" || fi.Refs[0].To != p+".notify" || fi.Refs[0].Kind != model.EdgeReferences {
		t.Errorf("alias reference: %+v", fi.Refs)
	}
	imports := map[string]string{}
	for _, i := range fi.Imports {
		imports[i.FQN] = i.Kind
	}
	if imports["ci/jobs/*.yml"] != "local" || imports["gitlab.example.com/ci/catalog/build@1"] != "component" {
		t.Errorf("imports: %v", imports)
	}
}

func TestJobs(t *testing.T) {
	fi := extract(t, "ci/jobs/deploy.yml")
	syms := map[string]model.Symbol{}
	for _, s := range fi.Symbols {
		syms[s.FQN] = s
	}
	const p = "web/.gitlab-ci#"
	tpl := syms[p+".deploy"]
	if tpl.Kind != model.KindClass || tpl.Name != "deploy" || tpl.Doc != "Shared deploy steps." || tpl.Signature != "stage: deploy" {
		t.Errorf(".deploy: %+v", tpl)
	}
	job := syms[p+"deploy:api"]
	if job.Kind != model.KindClass || job.Name != "api" || job.Signature != "extends: .deploy" {
		t.Errorf("deploy:api: %+v", job)
	}
	// The variable values are what tell deploy jobs apart.
	app := syms[p+"deploy:api.variables.APP"]
	if app.Kind != model.KindProperty || app.Signature != "APP: api" || app.Container != p+"deploy:api" {
		t.Errorf("APP: %+v", app)
	}
	if s := syms[p+".deploy.variables.VALUES_FILE"]; s.Signature != "VALUES_FILE: ${APP}/values/${ENV}.yaml" {
		t.Errorf("VALUES_FILE: %+v", s)
	}

	got := map[string]bool{}
	for _, r := range fi.Refs {
		got[r.From+" "+string(r.Kind)+" "+r.To] = r.Resolved
	}
	for _, edge := range []string{
		p + "deploy:api extends " + p + ".deploy",
		p + "deploy:api references " + p + "build",  // needs: name
		p + "deploy:api references " + p + "lint",   // needs: {job}
		p + "deploy:api references " + p + ".hooks", // !reference
	} {
		if !got[edge] {
			t.Errorf("edge %q missing from %v", edge, got)
		}
	}
	// A job of another project is not a local job.
	if got[p+"deploy:api references "+p+"package"] {
		t.Error("cross-project need reported as a local job")
	}
	if len(got) != 4 {
		t.Errorf("want 4 edges, got %v", got)
	}
}
