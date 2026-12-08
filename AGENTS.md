# AGENTS.md

Guidance for AI agents working in this repository.

## What this is

kartograf builds a code map (symbols, references, call graph) of a
project into SQLite and serves it to AI agents over MCP (stdio).
Tree-sitter parsing, language-agnostic core, PHP/Go/TS adapters, a
Helm chart adapter (text/template parser, no tree-sitter), an
optional type-inference enrichment layer (go/types, PHPStan).

## Build & test

cgo is required (tree-sitter, mattn/go-sqlite3) and so is the
`sqlite_fts5` build tag — a compile guard
(`internal/core/store/fts5guard.go`) fails the build without it.
Always go through the Makefile:

```sh
make check      # vet + test + fmt + build — run before every commit
make install    # go install into $GOPATH/bin (MCP configs point there)
```

Plain `go build ./...` will fail with `BUILD_WITH_TAG_sqlite_fts5...` —
that is intentional, add `-tags sqlite_fts5` or use make.

## Layout

- `cmd/kartograf` — CLI (cobra): index, serve, enrich, outline,
  hidden parse-tree.
- `internal/core/model` — language-neutral types (`Symbol`, `Ref`,
  `Import`, `FileIndex`). Nothing language-specific belongs here.
- `internal/core/lang` — adapter contract + registry.
- `internal/core/indexer` — walk (gitignore-aware), worker pool,
  mtime/sha256 change detection, go.mod module map collection.
- `internal/core/store` — SQLite schema, bulk/incremental writers,
  FTS5, enrichment table.
- `internal/core/query` — read side used by MCP tools.
- `internal/lang/php`, `internal/lang/golang`, `internal/lang/ts` —
  tree-sitter adapters.
- `internal/lang/helm` — Helm charts: `text/template/parse` for
  templates, yaml.v3 for values and Chart.yaml.
- `internal/lang/gitlabci` — GitLab CI: jobs, `extends`, variables.
- `internal/lang/toml` — TOML config keys and `${VAR}` substitutions.
- `internal/lang/sqlref` — tables named by SQL in source strings
  (`table#NAME`), shared by the code adapters; `internal/lang/sql`
  runs the same scan over `.sql` files.
- `internal/lang/envref` — environment variable references shared
  by the code adapters.
- `internal/enrich` — go/types pass and PHPStan rule scaffolding +
  JSONL import.
- `internal/mcpserver` — MCP tool definitions.
- `internal/taskctx` — per-branch working notes in the git common
  dir, outside the index database. `find_task` walks nested git
  repos; `.kartograf.yml` `task.branch` is an optional `{id}` template
  (empty means the branch name contains the id).

## Hard-won rules (do not relearn these the hard way)

- **Schema changes**: any change to the SQLite schema requires bumping
  `schemaVersion` in `internal/core/store/store.go`. A mismatch
  silently deletes and rebuilds the database — that is the designed
  migration strategy; never write ALTER migrations.
- **FQN dialects**: PHP `App\Ns\Class::method()`, Go
  `module/pkg.Type.Method()`, TS `path/module#Class.method()` (module
  = extensionless file path, trailing `/index` stripped). Symbol IDs
  prefix the language (`php:...`, `go:...`, `ts:...`). Query helpers
  (`methodSplit`, `memberSep`, suffix lookup) must stay
  separator-agnostic across all dialects.
- **tree-sitter node kinds**: never trust documentation or memory —
  dump the real CST with `kartograf parse-tree file.{php,go}` (hidden
  command) and verify. Grammar quirks live in the adapter tests'
  `testdata/` fixtures; extend those fixtures when touching extraction.
- **MCP output schemas**: Claude Code rejects tools whose
  `outputSchema` is not a JSON object — wrap list results in a struct
  (`{results: [...]}`), never return a bare slice as the Out type.
- **PHPStan enrichment**: the rule class is loaded via
  `--autoload-file` (bootstrapFiles is too late for DI container
  construction). Edges travel as pseudo-errors with identifier
  `kartograf.edge` through `--error-format=json` — do NOT switch to a
  side-channel output file: PHPStan's result cache skips unchanged
  files and would silently drop their edges.
- **Enrichment lifecycle**: `.kartograf/enrich.<source>.jsonl` is the
  source of truth — at the root and in every nested project directory
  (`enrich.Discover` walks the tree past .git/vendor/dot-dirs/excludes).
  `ext_edges` are keyed by `origin` (root-relative path of the exchange
  file) and replaced wholesale per origin on import, auto-imported by
  index/serve on mtime change, and dropped when the file is deleted.
  Tool-reported paths resolve inside the owning project first
  (`Exchange.Prefix`), then root-relative, then by longest suffix.
- **TS specifics**: JSX component renders are `calls` edges with a
  `()` target so they join function-component FQNs; unqualified names
  resolve only through imports or file-local declarations (JS scoping
  — unknown names are globals and are skipped). Barrel re-exports
  (`export { A } from`, `export * from`) are `reexports` edges
  (`barrel#*` is a star of the whole module). References, callers,
  callees and impact follow them a few hops. Vendor files still skip
  those edges (`SkipRefs`).
- **Helm specifics**: the adapter claims `.yaml/.yml/.tpl/.txt` but
  implements `lang.Scoped` — the indexer keeps only files under a
  directory with a `Chart.yaml` (`ExtractOptions.Charts`), so YAML
  elsewhere never enters the index. Template names are global FQNs
  (`nats.fullname()`), as Helm resolves them; values keys are
  `<chart dir>#Values.a.b` with one declaration per values file. A
  values reference inside a `define` is `resolved=false` (the context
  is the caller's). `define` ranges come from a hand scan of the
  actions: the parser keeps no end position for them.
- **Shared extensions**: the registry keeps several adapters per
  extension; `lang.Resolve(path, opts)` picks the first that is not
  `Scoped` or owns the path, `lang.ForPath` is only the cheap "does
  anyone handle this extension" check. A second unscoped adapter for
  an extension would shadow everything after it.
- **GitLab CI specifics**: a pipeline is `.gitlab-ci.yml` plus its
  `include: local:` files, found by the indexer after the walk
  (`ExtractOptions.Pipelines`: file -> pipeline directory); all of
  them share the FQN prefix `<dir>/.gitlab-ci#`. Jobs are classes so
  `extends` rides the hierarchy tools. YAML anchors do not cross
  files (GitLab rejects that too), so aliases resolve per file.
- **Environment variables** have one language-neutral FQN,
  `env#NAME` (`internal/lang/envref`). Code adapters add `references`
  edges with `envref.Attach` — a regex scan run *after* the symbol
  walk, because the edge starts at the symbol around the line. The
  Helm adapter declares them (constants) from `env:` blocks and
  upper-case `- name:` items. A new way of reading a variable is one
  more pattern in the adapter's `envReads`. TOML configs are scanned
  line by line and never parsed: `Key = ${VAR:-[...]}` is not valid
  TOML until the variable is expanded.
- **Database tables** have one language-neutral FQN, `table#NAME`
  (`internal/lang/sqlref`): reads are `references` edges, writes are
  `writes` edges, `CREATE TABLE` declares. It is a regex scan of the
  whole file run after the symbol walk, like `envref`, and every rule
  in it exists because real code matched without it (ES imports, Go's
  `select {`, `EXTRACT(x FROM y)`, `:from` placeholders, CTE names,
  prose in comments and log messages) — each has a line in
  `TestLookAlikes`; add one before loosening anything.
- **Vendor code** is indexed shallow (`SkipRefs`): declarations and
  hierarchy only. Don't emit call edges from vendor files.
- **Bulk vs incremental writes**: an empty database takes
  `BeginBulkWrite` (indexes/triggers dropped, FTS rebuilt once at
  commit). Incremental runs rely on the FTS triggers; keep both paths
  working when touching the store.

## Testing against real projects

Index a real project of each language and eyeball the numbers (a large
PHP monolith with vendor: ~79k files, cold ~19s; typical Go/TS repos:
under 2s):

```sh
kartograf index /path/to/some/project
```

To smoke-test the MCP server without a client, pipe JSON-RPC to
`kartograf serve --no-index <root>` — and keep stdin open (append a
`sleep` in the pipe), otherwise the server exits on EOF before
replying.

## Conventions

- Comments and identifiers in English; README is bilingual
  (README.md en, README.ru.md ru) — update both.
- Commit messages: what changed and why, with measured numbers when
  the change is about performance or coverage.
- New language adapters implement `lang.Language`, register in
  `cmd/kartograf/main.go`, put grammar fixtures in `testdata/`, and
  must not leak language specifics into `internal/core`.
