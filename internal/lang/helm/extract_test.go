package helm

import (
	"os"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/model"
)

// The fixture chart is extracted as if it lived at charts/demo of the
// indexed project.
var charts = map[string]string{"charts/demo": "demo"}

func extract(t *testing.T, rel string) *model.FileIndex {
	t.Helper()
	src, err := os.ReadFile("testdata/demo/" + rel)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := New().ExtractFile("charts/demo/"+rel, src, lang.ExtractOptions{Charts: charts})
	if err != nil {
		t.Fatal(err)
	}
	if fi.HasErrors {
		t.Errorf("%s: unexpected parse errors", rel)
	}
	return fi
}

func symbols(fi *model.FileIndex) map[string]model.Symbol {
	out := map[string]model.Symbol{}
	for _, s := range fi.Symbols {
		out[s.FQN] = s
	}
	return out
}

// refs maps "from kind to" to the resolved flag.
func refs(fi *model.FileIndex) map[string]bool {
	out := map[string]bool{}
	for _, r := range fi.Refs {
		out[r.From+" "+string(r.Kind)+" "+r.To] = r.Resolved
	}
	return out
}

func TestOwns(t *testing.T) {
	opts := lang.ExtractOptions{Charts: charts}
	cases := map[string]bool{
		"charts/demo/Chart.yaml":                true,
		"charts/demo/templates/deployment.yaml": true,
		"charts/demo/templates/_helpers.tpl":    true,
		"charts/demo/templates/NOTES.txt":       true,
		"charts/demo/values.yaml":               true,
		"charts/demo/values-production.yaml":    true,
		"charts/demo/values/production.yaml":    true,
		"charts/demo/README.txt":                false,
		"charts/demo/ci/pipeline.yaml":          false,
		"charts/values/production.yaml":         false, // no Chart.yaml above
		"templates/deployment.yaml":             false,
		".gitlab-ci.yml":                        false,
	}
	a := New()
	for p, want := range cases {
		if got := a.Owns(p, opts); got != want {
			t.Errorf("Owns(%s) = %v, want %v", p, got, want)
		}
	}
}

func TestHelpers(t *testing.T) {
	fi := extract(t, "templates/_helpers.tpl")
	syms := symbols(fi)
	name, ok := syms["demo.name()"]
	if !ok || name.Kind != model.KindFunction || name.Name != "name" {
		t.Fatalf("demo.name(): %+v", name)
	}
	if name.Doc != "Expand the name of the chart." || name.Range.StartLine != 4 || name.Range.EndLine != 6 {
		t.Errorf("demo.name() doc/range: %q %+v", name.Doc, name.Range)
	}
	// A "}}" inside a string literal must not end the action early.
	if img := syms["image()"]; img.Range.StartLine != 17 || img.Range.EndLine != 19 {
		t.Errorf("image() range: %+v", img.Range)
	}
	if labels := syms["demo.labels()"]; labels.Range.EndLine != 15 {
		t.Errorf("demo.labels() must close at its own end, not a nested one: %+v", labels.Range)
	}

	got := refs(fi)
	for edge, resolved := range map[string]bool{
		"demo.labels() calls demo.name()": true,
		// Values read by a named template depend on the caller's context.
		"demo.name() references charts/demo#Values.nameOverride": false,
		"demo.labels() references charts/demo#Values.app.labels": false,
	} {
		if r, ok := got[edge]; !ok || r != resolved {
			t.Errorf("edge %q: present=%v resolved=%v, want resolved=%v", edge, ok, r, resolved)
		}
	}
}

func TestManifest(t *testing.T) {
	fi := extract(t, "templates/deployment.yaml")
	syms := symbols(fi)
	const dep, svc = "charts/demo/templates/deployment#Deployment", "charts/demo/templates/deployment#Service"
	if s := syms[dep]; s.Kind != model.KindClass || s.Range.StartLine != 1 || s.Range.EndLine != 26 {
		t.Errorf("Deployment: %+v", s)
	}
	if s := syms[svc]; s.Kind != model.KindClass || s.Range.StartLine != 28 || s.Range.EndLine != 34 {
		t.Errorf("Service: %+v", s)
	}

	got := refs(fi)
	const v = "charts/demo#Values."
	for edge, resolved := range map[string]bool{
		dep + " calls demo.name()":                        true,
		dep + " calls demo.labels()":                      true,
		dep + " calls image()":                            true, // {{ template }}
		dep + " references " + v + "resources":            true,
		dep + " references " + v + "app.replicaCount":     true,
		dep + " references " + v + "nodeSelector":         true,
		dep + " references " + v + "containers":           true,
		dep + " references " + v + "app.env":              true, // $.Values inside range
		dep + " references " + v + "resources.limits.cpu": true, // through $res
		dep + " references " + v + "probes.liveness.path": true, // through with
		dep + " references " + v + "app.time-zone":        true, // index with a literal key
		svc + " calls go-app-lib.name()":                  true,
		svc + " references " + v + "service.enabled":      true,
		svc + " references " + v + "service.port":         true,
	} {
		if r, ok := got[edge]; !ok || r != resolved {
			t.Errorf("edge %q: present=%v resolved=%v, want resolved=%v", edge, ok, r, resolved)
		}
	}
	// Fields of a range item are not values paths.
	for edge := range got {
		if edge == dep+" references "+v+"name" || edge == dep+" references "+v+"containers.name" {
			t.Errorf("range item field leaked as a values reference: %q", edge)
		}
	}
	// index consumed .Values.app together with its key.
	if _, ok := got[dep+" references "+v+"app"]; ok {
		t.Error("index base must not be reported apart from the indexed key")
	}
}

func TestSkipRefs(t *testing.T) {
	src, err := os.ReadFile("testdata/demo/templates/_helpers.tpl")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := New().ExtractFile("charts/demo/templates/_helpers.tpl", src, lang.ExtractOptions{Charts: charts, SkipRefs: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(fi.Symbols) != 3 || len(fi.Refs) != 0 {
		t.Errorf("vendor extraction: %d symbols, %d refs", len(fi.Symbols), len(fi.Refs))
	}
}

func TestValues(t *testing.T) {
	fi := extract(t, "values/production.yaml")
	syms := symbols(fi)
	const v = "charts/demo#Values."
	want := map[string]string{ // fqn -> signature
		v + "app":                  "",
		v + "app.env":              "env: production",
		v + "app.replicaCount":     "replicaCount: 3",
		v + "app.labels.team":      "team: core",
		v + "resources.limits.cpu": `cpu: "500m"`,
		v + "containers":           "containers: [1 items]",
		v + "service.port":         "port: 8080",
		v + "notes":                "notes: first line …",
	}
	for fqn, sig := range want {
		s, ok := syms[fqn]
		if !ok || s.Kind != model.KindProperty || s.Signature != sig {
			t.Errorf("%s: present=%v kind=%q signature=%q, want %q", fqn, ok, s.Kind, s.Signature, sig)
		}
	}
	if _, ok := syms[v+"containers.name"]; ok {
		t.Error("sequence items must not be declared")
	}
	app := syms[v+"app"]
	if app.Doc != "Application settings." || app.Range.StartLine != 2 || app.Range.EndLine != 6 {
		t.Errorf("app doc/range: %q %+v", app.Doc, app.Range)
	}
	if c := syms[v+"app.env"].Container; c != v+"app" {
		t.Errorf("app.env container = %q", c)
	}
	if n := syms[v+"notes"]; n.Range.StartLine != 17 || n.Range.EndLine != 19 {
		t.Errorf("notes range: %+v", n.Range)
	}
}

func TestChartDependencies(t *testing.T) {
	fi := extract(t, "Chart.yaml")
	got := map[string]string{}
	for _, i := range fi.Imports {
		got[i.Alias] = i.FQN
	}
	if got["go-app-lib"] != "oci://registry.example.com/charts/go-app/go-app-lib" || got["cache"] != "file://../redis/redis" {
		t.Errorf("imports: %v", got)
	}
}

func TestEnvDeclarations(t *testing.T) {
	// A values file sets variables inside list items, as a map and as
	// a {name, value} list.
	vals := symbols(extract(t, "values/production.yaml"))
	if s := vals["env#MAIL_DSN"]; s.Kind != model.KindConstant || s.Signature != `MAIL_DSN: "smtp://mail"` || s.Range.StartLine != 24 {
		t.Errorf("env#MAIL_DSN: %+v", s)
	}
	if s := vals["env#QUEUE_NAME"]; s.Kind != model.KindConstant || s.Signature != "QUEUE_NAME: mail" {
		t.Errorf("env#QUEUE_NAME: %+v", s)
	}
	if _, ok := vals["env#lowercase"]; ok {
		t.Error("a lower-case key is not an environment variable")
	}
	// A template sets them by name; the container name next to it is
	// lower case and is not one.
	job := symbols(extract(t, "templates/job.yaml"))
	if s := job["env#DATABASE_URL"]; s.Kind != model.KindConstant || s.Range.StartLine != 9 {
		t.Errorf("env#DATABASE_URL: %+v", s)
	}
	if _, ok := job["env#migrate"]; ok {
		t.Error("container name declared as an environment variable")
	}
}
