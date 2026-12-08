package query

import (
	"regexp"
	"strings"
)

// Patterns are text, not a running app. A route registered only at
// runtime (a container, a loop, a variable) will not appear.
//
// The Go half is case-sensitive and wants the path literal to start
// with "/": that is what tells r.Get("/users", h) from
// header.Get("User-Agent").
const (
	routePattern = `(?i:Route::(get|post|put|patch|delete|any|match)\s*\(|#\[Route\s*\(|\b(app|router)\.(get|post|put|patch|delete|all|use)\s*\(\s*['"` + "`" + `]/)` +
		`|\.(HandleFunc|Handle)\(\s*"([A-Z]+ )?/` +
		`|\.Path(Prefix)?\(\s*"/` +
		`|\.(Get|Post|Put|Patch|Delete|Head|Options|Any|GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS|Group|Route|Mount)\(\s*"/`
	commandPattern = `(?i)(extends\s+Command\b|cobra\.Command\s*\{|Use:\s*"|Console\\Command)`
	sqlPattern     = `(?i)\b(select\s+.+\s+from|insert\s+into|update\s+\S+\s+set|delete\s+from)\b`
)

// Route is one route registration found in source. Method and Path are
// filled when the line spells them out; Text is always the line.
type Route struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	Text   string `json:"text"`
}

// ProjectMap is a short list of routes, commands and SQL strings written
// in source. It does not execute the application.
type ProjectMap struct {
	Routes   []Route     `json:"routes"`
	Commands []CodeMatch `json:"commands"`
	SQL      []CodeMatch `json:"sql"`
}

// ProjectMap scans non-vendor files for route, command and SQL lines.
// limit caps each list; pathPrefix narrows a multi-project index to
// one project. The result is a text scan.
func (e *Engine) ProjectMap(limit int, pathPrefix string) (ProjectMap, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 200 {
		limit = 200
	}
	out := ProjectMap{Routes: []Route{}}
	routes, _, err := e.SearchCode(routePattern, true, pathPrefix, limit)
	if err != nil {
		return ProjectMap{}, err
	}
	for _, m := range routes {
		method, path := parseRoute(m.Text)
		out.Routes = append(out.Routes, Route{File: m.File, Line: m.Line, Method: method, Path: path, Text: m.Text})
	}
	if out.Commands, _, err = e.SearchCode(commandPattern, true, pathPrefix, limit); err != nil {
		return ProjectMap{}, err
	}
	if out.SQL, _, err = e.SearchCode(sqlPattern, true, pathPrefix, limit); err != nil {
		return ProjectMap{}, err
	}
	if out.Commands == nil {
		out.Commands = []CodeMatch{}
	}
	if out.SQL == nil {
		out.SQL = []CodeMatch{}
	}
	return out, nil
}

var (
	// gorilla/mux: r.Methods("GET", http.MethodHead).Path("/x") in
	// either order.
	muxMethods = regexp.MustCompile(`\.Methods\(([^)]*)\)`)
	muxPath    = regexp.MustCompile(`\.Path(Prefix)?\(\s*"(/[^"]*)"`)
	methodName = regexp.MustCompile(`"([A-Za-z]+)"|Method([A-Z][a-z]+)`)
	// net/http: mux.Handle("/x", h), and "GET /x" since Go 1.22.
	stdHandle = regexp.MustCompile(`\.(?:HandleFunc|Handle)\(\s*"(?:([A-Z]+) )?(/[^"]*)"`)
	// chi, gin, echo, fiber, express: r.Get("/x", h).
	verbCall = regexp.MustCompile("(?i)\\.(get|post|put|patch|delete|head|options|any|all)\\(\\s*[\"'`](/[^\"'`]*)")
	// Grouping calls carry a path prefix and no method.
	groupCall      = regexp.MustCompile(`\.(?:Group|Route|Mount)\(\s*"(/[^"]*)"`)
	phpStatic      = regexp.MustCompile(`(?i)Route::(\w+)\s*\(\s*['"]([^'"]*)`)
	phpAttr        = regexp.MustCompile(`#\[Route\s*\(\s*['"]([^'"]*)['"]`)
	phpAttrMethods = regexp.MustCompile(`methods:\s*\[([^\]]*)\]`)
)

// parseRoute pulls the HTTP method and path out of a matched line.
// Either may come back empty: the line still shows in Text.
func parseRoute(text string) (method, path string) {
	if m := muxPath.FindStringSubmatch(text); m != nil {
		path = m[2]
		if m[1] != "" {
			path += "*" // PathPrefix
		}
		if mm := muxMethods.FindStringSubmatch(text); mm != nil {
			method = methodList(mm[1])
		}
		return method, path
	}
	if m := stdHandle.FindStringSubmatch(text); m != nil {
		return m[1], m[2]
	}
	if m := phpStatic.FindStringSubmatch(text); m != nil {
		return strings.ToUpper(m[1]), m[2]
	}
	if m := phpAttr.FindStringSubmatch(text); m != nil {
		if mm := phpAttrMethods.FindStringSubmatch(text); mm != nil {
			method = methodList(mm[1])
		}
		return method, m[1]
	}
	if m := verbCall.FindStringSubmatch(text); m != nil {
		return strings.ToUpper(m[1]), m[2]
	}
	if m := groupCall.FindStringSubmatch(text); m != nil {
		return "", m[1] + "*"
	}
	return "", ""
}

// methodList normalizes `"GET", http.MethodHead` to "GET,HEAD".
func methodList(args string) string {
	var out []string
	for _, m := range methodName.FindAllStringSubmatch(args, -1) {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		out = append(out, strings.ToUpper(name))
	}
	return strings.Join(out, ",")
}
