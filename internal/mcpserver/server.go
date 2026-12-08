// Package mcpserver exposes the code index to AI agents over the
// Model Context Protocol (stdio transport).
package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dev-manul/kartograf/internal/core/query"
)

const defaultLimit = 50

// graphInstructions tell the agent when the index beats a text search.
// Clients that defer tool schemas show the model only tool names until
// it asks for one, so without this it falls back to grep for questions
// the graph answers in one call.
const graphInstructions = "This server holds an index of the project's symbols and call graph (every repository under the root). " +
	"Ask it before searching files by text. " +
	"Where something is declared: get_symbol with the name (a short name works), or search_symbols for a fuzzy match. " +
	"How it works: explore. Who calls it: get_callers. Every place that uses it: find_references. What it calls: get_callees. " +
	"What a change would break: impact, or branch_impact for the whole diff of a branch. Subclasses and implementations: class_hierarchy. What a file declares: file_outline. " +
	"Strings, config keys and anything that is not a symbol: search_code. Routes, commands and SQL: project_map. " +
	"Helm charts are indexed too: named templates, values keys and the manifests that read them. " +
	"So are GitLab CI pipelines: a job is a class whose members are its variables, and class_hierarchy on a template lists the jobs that extend it. " +
	"An environment variable is the symbol env#NAME: get_symbol shows where a chart sets it, find_references the code and config keys that read it. " +
	"A database table is table#name: find_references lists the functions whose SQL reads or writes it. " +
	"Fall back to grep only for files the index does not hold."

// New builds the MCP server with all kartograf tools registered.
// root is the project directory task-context notes are stored for.
func New(q *query.Engine, root, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "kartograf",
		Title:   "Kartograf code map",
		Version: version,
	}, &mcp.ServerOptions{Instructions: graphInstructions + "\n\n" + taskContextInstructions})
	register(s, q)
	registerTaskContext(s, q, root)
	return s
}

type searchIn struct {
	Query  string `json:"query" jsonschema:"free-text search over symbol names, FQNs and doc comments; multiple words are ANDed, each matched as a prefix"`
	Kind   string `json:"kind,omitempty" jsonschema:"optional filter: class, interface, trait, enum, enum_case, method, function, property, constant"`
	Name   string `json:"name,omitempty" jsonschema:"optional exact symbol name filter: name=create matches create() but not createUser()"`
	Limit  int    `json:"limit,omitempty" jsonschema:"max results per page, default 50, max 500"`
	Offset int    `json:"offset,omitempty" jsonschema:"skip this many results (pagination; ordering is stable: project, then tests, then vendor, FTS rank within)"`
	// PathPrefix narrows a workspace-wide index to one project: the first
	// path segment of every result is the repository directory.
	PathPrefix string `json:"pathPrefix,omitempty" jsonschema:"only symbols in files under this root-relative path prefix, e.g. api/src/ or domain-checker/"`
}

type fqnIn struct {
	FQN          string `json:"fqn" jsonschema:"symbol FQN, e.g. App\\Service\\Foo or App\\Service\\Foo::bar() or App\\Service\\Foo::$prop; a bare trailing segment like Foo::bar() also works"`
	Limit        int    `json:"limit,omitempty" jsonschema:"max results, default 50, max 500"`
	PathPrefix   string `json:"pathPrefix,omitempty" jsonschema:"only edges in files under this root-relative path prefix, e.g. api/src/"`
	ExcludeTests bool   `json:"excludeTests,omitempty" jsonschema:"drop edges located in test files/directories"`
}

func edgeFilter(in fqnIn) query.EdgeFilter {
	return query.EdgeFilter{PathPrefix: in.PathPrefix, ExcludeTests: in.ExcludeTests}
}

type getSymbolIn struct {
	FQN           string `json:"fqn" jsonschema:"symbol FQN; a bare trailing segment like UserService also works"`
	IncludeSource bool   `json:"includeSource,omitempty" jsonschema:"include the declaration source code (200-line window)"`
	SourceOffset  int    `json:"sourceOffset,omitempty" jsonschema:"start the source window this many lines below the declaration start — page through long bodies (the truncation marker names the next offset)"`
}

type outlineIn struct {
	Path string `json:"path" jsonschema:"project-root-relative file path with forward slashes"`
}

type symbolOut struct {
	query.SymbolHit
	Members []query.SymbolHit `json:"members,omitempty"`
	// SameValue lists constants elsewhere set to the same string.
	SameValue []query.SymbolHit `json:"sameValue,omitempty"`
	Source    string            `json:"source,omitempty"`
}

// Claude Code requires tool output schemas to be objects, so list
// results are wrapped.
type symbolsOut struct {
	Results []query.SymbolHit `json:"results"`
	// Total is the number of matches regardless of limit/offset;
	// Truncated signals that results is an incomplete page.
	Total     int  `json:"total"`
	Truncated bool `json:"truncated"`
}

type declarationsOut struct {
	Declarations []symbolOut `json:"declarations"`
}

type edgesOut struct {
	Results []query.EdgeHit `json:"results"`
	Notice  string          `json:"notice,omitempty"`
}

type hierarchyOut struct {
	Ancestors   []query.Relative `json:"ancestors"`
	Descendants []query.Relative `json:"descendants"`
}

const maxLimit = 500

func limit(n int) int {
	switch {
	case n <= 0:
		return defaultLimit
	case n > maxLimit:
		return maxLimit
	default:
		return n
	}
}

// nonNil keeps empty results as [] (not null) in JSON output.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// methodSplitForImpact extracts the container FQN from a member FQN
// ("A\\B::m()" -> "A\\B", "pkg.T.M()" -> "pkg.T").
func methodSplitForImpact(fqn string) (string, string, bool) {
	if c, m, found := strings.Cut(fqn, "::"); found {
		return c, m, true
	}
	if strings.HasSuffix(fqn, "()") {
		if i := strings.LastIndex(fqn, "."); i >= 0 {
			return fqn[:i], fqn[i+1:], true
		}
	}
	return "", "", false
}

// resolveFQN expands a short name ("Foo::bar()", "Button") into the
// full FQN via the symbol table, so every graph tool honors the
// "a bare trailing segment also works" promise, not just get_symbol.
func resolveFQN(q *query.Engine, fqn string) string {
	if hits, err := q.GetSymbol(fqn); err == nil && len(hits) > 0 {
		return hits[0].FQN
	}
	return fqn
}

func register(s *mcp.Server, q *query.Engine) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "search_symbols",
		Description: "Search code symbols (classes, methods, functions, constants...) by name or doc text. " +
			"Args: query (free text), kind, name (exact symbol name), pathPrefix (restrict to one project/directory), limit (max 500), offset. " +
			"Returns FQN, kind, file:line, signature, plus total/truncated for the full match count " +
			"(set limit=1 to just count). Project symbols rank before vendor ones.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in searchIn) (*mcp.CallToolResult, symbolsOut, error) {
		lim := limit(in.Limit)
		hits, total, err := q.SearchSymbols(in.Query, in.Kind, in.Name, in.PathPrefix, lim, max(in.Offset, 0))
		return nil, symbolsOut{
			Results:   nonNil(hits),
			Total:     total,
			Truncated: in.Offset > 0 || len(hits) < total,
		}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "get_symbol",
		Description: "Get a symbol's declaration details. Args: fqn (full FQN or bare trailing segment " +
			"like UserService or Foo::bar()), includeSource (bool). Returns location, signature, doc, " +
			"members (for classes/interfaces/traits/enums) and optionally source code. For a constant set to a string, " +
			"sameValue lists constants elsewhere holding the same string — the other side of a queue, topic, header or event " +
			"name shared between services. To read a " +
			"method/function body before editing it, ONE call with includeSource=true is enough — " +
			"no extra file reads needed.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in getSymbolIn) (*mcp.CallToolResult, declarationsOut, error) {
		var zero declarationsOut
		hits, err := q.GetSymbol(in.FQN)
		if err != nil {
			return nil, zero, err
		}
		if len(hits) == 0 {
			return nil, zero, fmt.Errorf("symbol %q not found; try search_symbols", in.FQN)
		}
		out := make([]symbolOut, 0, len(hits))
		for _, h := range hits {
			o := symbolOut{SymbolHit: h}
			switch h.Kind {
			case "class", "interface", "trait", "enum":
				if members, err := q.Members(h.FQN); err == nil {
					o.Members = members
				}
			case "constant":
				if same, err := q.SameValue(h, 15); err == nil {
					o.SameValue = same
				}
			}
			if in.IncludeSource {
				if src, err := q.Source(h, max(in.SourceOffset, 0), 200); err == nil {
					o.Source = src
				}
			}
			out = append(out, o)
		}
		return nil, declarationsOut{Declarations: out}, nil
	})

	type projectMapIn struct {
		Limit      int    `json:"limit,omitempty" jsonschema:"max rows in each of routes, commands and sql, default 30, max 200"`
		PathPrefix string `json:"pathPrefix,omitempty" jsonschema:"only files under this root-relative path prefix, e.g. api/ — one project of a multi-project root"`
	}
	type projectMapOut struct {
		Routes   []query.Route     `json:"routes"`
		Commands []query.CodeMatch `json:"commands"`
		SQL      []query.CodeMatch `json:"sql"`
		Notice   string            `json:"notice,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "project_map",
		Description: "Text scan of routes, console commands and SQL strings written in source. " +
			"Routes carry the HTTP method and path when the line spells them out: PHP Route:: and #[Route], " +
			"Go net/http, gorilla/mux, chi, gin and echo, Express. " +
			"Use this to find which handler serves a URL or what a service exposes, without running it. " +
			"Args: limit (per list), pathPrefix (one project of a multi-project root). " +
			"Routes and commands assembled only at runtime are absent. Each list is capped.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in projectMapIn) (*mcp.CallToolResult, projectMapOut, error) {
		got, err := q.ProjectMap(in.Limit, in.PathPrefix)
		if err != nil {
			return nil, projectMapOut{}, err
		}
		return nil, projectMapOut{
			Routes: got.Routes, Commands: got.Commands, SQL: got.SQL,
			Notice: "Text scan of source, not a running app. A route or command built only at runtime is not listed.",
		}, nil
	})

	type danglingIn struct {
		Prefix string `json:"prefix" jsonschema:"FQN prefix to check, e.g. api#Values. for one chart's values, env# for environment variables, web/.gitlab-ci# for a pipeline"`
		Limit  int    `json:"limit,omitempty" jsonschema:"max rows in each list, default 50, max 500"`
	}
	type danglingOut struct {
		Missing      []query.EdgeHit   `json:"missing"`
		Unused       []query.SymbolHit `json:"unused"`
		MissingTotal int               `json:"missingTotal"`
		UnusedTotal  int               `json:"unusedTotal"`
		Notice       string            `json:"notice,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "find_dangling",
		Description: "What does not line up under an FQN prefix: names that are referenced but declared nowhere (missing), " +
			"and declarations nothing refers to (unused). Use it to check a Helm chart (prefix <chart dir>#Values.): keys templates read " +
			"that no values file sets, and keys set that no template reads. With prefix env# it lists environment variables " +
			"code reads that no chart sets, and the reverse. A config branch read as a whole counts as a use of every key in it. " +
			"Args: prefix, limit.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in danglingIn) (*mcp.CallToolResult, danglingOut, error) {
		if strings.TrimSpace(in.Prefix) == "" {
			return nil, danglingOut{}, fmt.Errorf("prefix is required, e.g. api#Values. or env#")
		}
		got, err := q.Dangling(in.Prefix, limit(in.Limit))
		if err != nil {
			return nil, danglingOut{}, err
		}
		return nil, danglingOut{
			Missing: got.Missing, Unused: got.Unused, MissingTotal: got.MissingTotal, UnusedTotal: got.UnusedTotal,
			Notice: "Static view of the index. A missing name may be supplied at deploy time (--set, a secret, a parent chart); " +
				"a key read under if, with or default is optional by design; an unused one may be read by code or a library the index does not hold. Each missing name is shown at its first reference.",
		}, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "find_references",
		Description: "Find all places referencing a symbol (calls, instantiations, type hints, instanceof, " +
			"constant access, inheritance). Args: fqn (or bare name), limit. Each edge carries " +
			"source (ast | phpstan | go-types) and resolved (false = heuristic match).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in fqnIn) (*mcp.CallToolResult, edgesOut, error) {
		fqn := resolveFQN(q, in.FQN)
		hits, err := q.References(fqn, limit(in.Limit), edgeFilter(in))
		return nil, edgesOut{Results: nonNil(hits), Notice: q.GraphNotice(fqn)}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "get_callers",
		Description: "Who calls this method/function? Args: fqn (or bare name), limit. For methods the class " +
			"hierarchy is considered: calls via a parent interface/class reference are included and marked " +
			"resolved=false. Edges carry source (ast | phpstan | go-types). Optional pathPrefix/excludeTests filters.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in fqnIn) (*mcp.CallToolResult, edgesOut, error) {
		fqn := resolveFQN(q, in.FQN)
		hits, err := q.Callers(fqn, limit(in.Limit), edgeFilter(in))
		return nil, edgesOut{Results: nonNil(hits), Notice: q.GraphNotice(fqn)}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_callees",
		Description: "What does this method/function call or instantiate? Lists outgoing call edges in source order.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in fqnIn) (*mcp.CallToolResult, edgesOut, error) {
		fqn := resolveFQN(q, in.FQN)
		hits, err := q.Callees(fqn, limit(in.Limit), edgeFilter(in))
		return nil, edgesOut{Results: nonNil(hits), Notice: q.GraphNotice(fqn)}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "class_hierarchy",
		Description: "Full inheritance neighborhood of a class/interface/trait: transitive ancestors " +
			"(what it extends/implements/uses) and descendants (subclasses and implementations).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in fqnIn) (*mcp.CallToolResult, hierarchyOut, error) {
		up, down, err := q.Hierarchy(resolveFQN(q, in.FQN))
		return nil, hierarchyOut{Ancestors: nonNil(up), Descendants: nonNil(down)}, err
	})

	type exploreIn struct {
		FQN        string `json:"fqn" jsonschema:"symbol FQN or bare trailing segment (UserService, Foo::bar())"`
		SkipSource bool   `json:"skipSource,omitempty" jsonschema:"omit source code of the declaration (saves tokens)"`
		MaxEdges   int    `json:"maxEdges,omitempty" jsonschema:"max callers and callees each, default 15"`
	}
	type exploreOut struct {
		Declarations    []symbolOut      `json:"declarations"`
		Callers         []query.EdgeHit  `json:"callers"`
		Callees         []query.EdgeHit  `json:"callees"`
		Ancestors       []query.Relative `json:"ancestors"`
		Descendants     []query.Relative `json:"descendants"`
		ReferencesTotal int              `json:"referencesTotal"`
		Notice          string           `json:"notice,omitempty"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "explore",
		Description: "One-shot overview of a symbol: declaration with source, top callers and callees, " +
			"class hierarchy and total reference count in a single call. Args: fqn (or bare name), " +
			"skipSource, maxEdges. Start here for 'how does X work' questions; use the granular tools " +
			"(get_callers, find_references, ...) when you need one specific slice with filters.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in exploreIn) (*mcp.CallToolResult, exploreOut, error) {
		var out exploreOut
		fqn := resolveFQN(q, in.FQN)
		hits, err := q.GetSymbol(fqn)
		if err != nil {
			return nil, out, err
		}
		if len(hits) == 0 {
			return nil, out, fmt.Errorf("symbol %q not found; try search_symbols", in.FQN)
		}
		maxEdges := in.MaxEdges
		if maxEdges <= 0 || maxEdges > 100 {
			maxEdges = 15
		}
		for _, h := range hits[:min(len(hits), 3)] {
			o := symbolOut{SymbolHit: h}
			switch h.Kind {
			case "class", "interface", "trait", "enum":
				if members, err := q.Members(h.FQN); err == nil {
					o.Members = members
				}
			}
			if !in.SkipSource {
				if src, err := q.Source(h, 0, 120); err == nil {
					o.Source = src
				}
			}
			out.Declarations = append(out.Declarations, o)
		}
		out.Notice = q.GraphNotice(fqn)
		if callers, err := q.Callers(fqn, maxEdges, query.EdgeFilter{}); err == nil {
			out.Callers = nonNil(callers)
		}
		if callees, err := q.Callees(fqn, maxEdges, query.EdgeFilter{}); err == nil {
			out.Callees = nonNil(callees)
		}
		if up, down, err := q.Hierarchy(fqn); err == nil {
			out.Ancestors = nonNil(up)
			if len(down) > 50 {
				down = down[:50]
			}
			out.Descendants = nonNil(down)
		}
		out.ReferencesTotal, _ = q.ReferencesCount(fqn)
		return nil, out, nil
	})

	type searchCodeIn struct {
		Query      string `json:"query" jsonschema:"substring (case-insensitive) or regex to find in project file contents"`
		Regex      bool   `json:"regex,omitempty" jsonschema:"treat query as a Go regular expression"`
		PathPrefix string `json:"pathPrefix,omitempty" jsonschema:"only files under this root-relative path prefix"`
		Limit      int    `json:"limit,omitempty" jsonschema:"max matching lines, default 50, max 200"`
	}
	type searchCodeOut struct {
		Results   []query.CodeMatch `json:"results"`
		Truncated bool              `json:"truncated"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "search_code",
		Description: "Full-text search over the CONTENTS of indexed project files (vendor excluded) — for " +
			"string literals, metric ids, SQL aliases, config keys and anything else that is not a declared " +
			"symbol. search_symbols only sees symbol names; use this when it returns nothing. " +
			"Args: query, regex, pathPrefix, limit.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in searchCodeIn) (*mcp.CallToolResult, searchCodeOut, error) {
		lim := in.Limit
		if lim <= 0 || lim > 200 {
			lim = 50
		}
		hits, truncated, err := q.SearchCode(in.Query, in.Regex, in.PathPrefix, lim)
		if err != nil {
			return nil, searchCodeOut{}, err
		}
		return nil, searchCodeOut{Results: nonNil(hits), Truncated: truncated}, nil
	})

	type impactIn struct {
		FQN      string `json:"fqn" jsonschema:"symbol FQN or bare trailing segment"`
		Depth    int    `json:"depth,omitempty" jsonschema:"how many caller levels to walk, default 3, max 5"`
		PerLevel int    `json:"perLevel,omitempty" jsonschema:"max callers reported per level, default 25"`
	}
	type impactOut struct {
		Levels        []query.ImpactLevel `json:"levels"`
		AffectedTests []string            `json:"affectedTests"`
		TestsNote     string              `json:"testsNote,omitempty"`
		Truncated     bool                `json:"truncated"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "impact",
		Description: "Blast radius of changing a symbol: transitive callers grouped by distance " +
			"(direct callers = depth 1, their callers = depth 2, ...) plus test files that exercise " +
			"the affected code. Args: fqn (or bare name), depth (default 3), perLevel (default 25). " +
			"Lower bound: only exactly-resolved call edges are followed.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in impactIn) (*mcp.CallToolResult, impactOut, error) {
		var out impactOut
		depth := in.Depth
		if depth <= 0 || depth > 5 {
			depth = 3
		}
		perLevel := in.PerLevel
		if perLevel <= 0 || perLevel > 200 {
			perLevel = 25
		}
		fqn := resolveFQN(q, in.FQN)
		levels, tests, truncated, err := q.Impact(fqn, depth, perLevel)
		if err != nil {
			return nil, out, err
		}
		if len(tests) == 0 {
			// Test code sits outside the type-inference pass and mocks
			// defeat AST resolution, so direct call edges from tests
			// are rare — fall back to test files referencing the
			// symbol or its class in any way.
			targets := []string{fqn}
			if class, _, ok := methodSplitForImpact(fqn); ok {
				targets = append(targets, class)
			}
			if refs, err := q.TestFilesReferencing(targets, 20); err == nil && len(refs) > 0 {
				tests = refs
				out.TestsNote = "no call edges from tests reach this symbol; listed files reference the symbol or its class instead"
			} else {
				out.TestsNote = "no test references found in the graph — coverage may still exist via HTTP/acceptance tests"
			}
		}
		out.Levels = nonNil(levels)
		out.AffectedTests = nonNil(tests)
		out.Truncated = truncated
		return nil, out, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "file_outline",
		Description: "List all symbols declared in a file. Args: path (project-root-relative, " +
			"forward slashes; not 'file').",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in outlineIn) (*mcp.CallToolResult, symbolsOut, error) {
		var zero symbolsOut
		hits, err := q.FileOutline(in.Path)
		if err == nil && len(hits) == 0 {
			return nil, zero, fmt.Errorf("no symbols for %q — check that the path is project-root-relative", in.Path)
		}
		return nil, symbolsOut{Results: nonNil(hits), Total: len(hits)}, err
	})
}
