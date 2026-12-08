<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
    <img src="assets/logo.svg" width="140" alt="kartograf">
  </picture>
</p>

<h1 align="center">kartograf</h1>

<p align="center"><a href="README.ru.md">Русская версия</a></p>

Builds a code map of a project (symbols, references, call graph) and
serves it to AI agents over MCP. Parsing is tree-sitter based, the
core is language-agnostic; **PHP**, **Go** and **TypeScript/JavaScript**
adapters are implemented, plus **Helm** charts (named templates and
values) and **GitLab CI** pipelines (jobs and their variables).

## Features

- Symbol extraction: classes/interfaces/traits/enums (PHP), structs/
  interfaces/type aliases (Go), classes/interfaces/enums/type aliases
  and const arrow-function components (TS/JS, incl. TSX/JSX), methods,
  properties (incl. constructor promotion and parameter properties),
  constants, functions, doc comments.
- Reference edges resolved at extraction time with file-local
  knowledge: instantiations, static and instance calls (`$this->`,
  `self::`, `parent::`, typed properties and parameters, one hop
  through struct fields in Go), constant access, type hints,
  `instanceof`, attributes, inheritance and trait/embedding facts.
  JSX component renders become call edges; TS imports resolve through
  relative paths and workspace package names (package.json).
- Helm charts (any directory with a `Chart.yaml`): `define` blocks
  are functions and `include`/`template` are calls, so callers, callees
  and impact work on helpers; every key of a values file is a property
  (`api#Values.app.replicaCount`, one declaration per environment
  file) and `.Values.*` in templates are references to it, followed
  through `with`, `$x := .Values.a` and `index` with literal keys. A
  manifest (`api/templates/deployment#Deployment`) is the enclosing
  symbol of what its YAML document reads. A branch read whole
  (`toYaml .Values.resources`) counts as a heuristic reference to every
  key under it, and `find_dangling` lists the keys templates read that
  no values file sets and the keys nothing reads. YAML outside a chart
  is not indexed.
- GitLab CI pipelines: `.gitlab-ci.yml` and the files it includes
  with `local:` (globs and nested includes followed). A job or hidden
  template is a class (`web/.gitlab-ci#deploy:api`), `extends` is a
  hierarchy edge — `class_hierarchy` on a template lists the jobs
  built from it — and `needs`, `!reference` and YAML aliases are
  references. A job's variables are its members with the value in
  the signature, which is what tells one deploy job from another.
  Jobs that come from CI components or other projects are not
  resolved.
- Environment variables join a deployment to the code it configures,
  across languages: `env#DATABASE_URL` is declared where a chart sets
  it (an `env:` block of a values file, in either the map or the
  `{name, value}` form, or a `- name:` entry of a template) and
  referenced where code reads it — `os.Getenv` and `env:"..."` struct
  tags in Go, `getenv()` and `$_ENV` in PHP, `process.env` and
  `import.meta.env` in JS/TS, and `${NAME}` substitutions in TOML
  configs, where the reader is the config key (`svc/config#nats.Addr`).
  `find_references` on the variable lists its readers, `get_symbol`
  the files that set it and to what.
- Database tables are symbols too: `table#users` (or
  `table#stats.clicks` when the statement qualifies the name) for every
  table an SQL statement in PHP, Go, JS/TS source or a `.sql` file
  names literally. A `SELECT ... FROM/JOIN` is a `references` edge, an
  `INSERT`/`UPDATE`/`DELETE`/`ALTER`/`TRUNCATE TABLE`/`DROP` is a
  `writes` edge, and `CREATE TABLE` declares the table — so
  `find_references table#users` lists the functions that query the
  table, across services, with reads told from writes. Names that are
  interpolated or built by a query builder or an ORM are not seen.
- Services meet on shared strings: a queue routing key, a topic, a
  header or an event name is a constant in each service, in each
  service's language. `get_symbol` on a constant set to a string lists
  the constants elsewhere holding the same string (`sameValue`), so the
  publisher's side leads to the consumer's; `find_references` on each
  gives its users. Values under five characters are ignored.
- When the agent greps for a name the index holds (`grep`, `rg`,
  `git grep`, or Claude Code's own search tool), the PostToolUse hook
  adds where that symbol is declared and which tool answers the rest
  next to the search result. It never blocks the command and stays
  silent when the pattern names no indexed symbol. Claude Code and
  Codex; run `kartograf install hook` / `install codex` again to add it
  to an existing setup.
- The server's instructions tell the agent which tool answers which
  question (declaration, callers, references, impact), so a client
  that loads tool schemas on demand reaches for the graph before grep.
- Incremental indexing into SQLite + FTS5: stat fast path
  (mtime+size), sha256 as the source of truth, so branch switches
  reindex only real diffs. Vendor code is indexed shallow
  (declarations + hierarchy, no call graph).
- MCP server (stdio) with graph query tools; hierarchy-aware callers
  via recursive CTEs.
- Optional enrichment layer (`kartograf enrich`): full type inference
  on top of the file-local AST heuristics.
- Per-branch handoff note (`get_task_context` / `put_task_context`):
  what was done, key files, decisions, and what is left, stored in the
  git common dir. The agent writes it when work pauses, so a new chat
  days later can resume the task. Up to 8 KiB.

## Quick install (let your AI agent do it)

Prebuilt binaries for macOS (Intel/Apple Silicon) and Linux
(amd64/arm64) are attached to every
[release](https://github.com/dev-manul/kartograf/releases/latest).
Step-by-step instructions for AI agents live in
[docs/install-prompt.md](docs/install-prompt.md) — paste this into
Claude Code (or any agent with shell access) inside the project you
want indexed:

```text
Fetch https://raw.githubusercontent.com/dev-manul/kartograf/master/docs/install-prompt.md
and follow the instructions to install the kartograf MCP server for
this project.
```

Claude Desktop: download `kartograf.mcpb` from the
[latest release](https://github.com/dev-manul/kartograf/releases/latest)
and open it. Claude Desktop installs the server and asks for the
project directory.

## Building from source

The build requires the `sqlite_fts5` build tag (FTS5 support in
mattn/go-sqlite3); without it compilation fails on purpose with a
readable error. Use the Makefile:

```sh
make install        # go install -tags sqlite_fts5 ./cmd/kartograf
make check          # vet + test + fmt + build

kartograf index [root]                      # build/update the index
kartograf index --rebuild                   # from scratch
kartograf serve [root]                      # MCP server on stdio (updates the index on start)
kartograf outline path/to/File.php          # symbols of one file
kartograf outline --json path/to/File.php   # full FileIndex as JSON
kartograf install claude|cursor [root]     # register the MCP server for a client
kartograf install codex [root]              # Codex hooks: UserPromptSubmit, Stop, PostToolUse
kartograf install hook [root]               # Claude Code hooks: a symbol named in the prompt,
                                            # or grepped for, points the agent at the graph
kartograf self-update                       # update to the latest release
kartograf stats [root]                      # local tool-call counts and a token estimate
```

Each GitHub release lists the commits since the previous tag, one
English subject line each.

Registering in Claude Code:

```sh
claude mcp add kartograf -- kartograf serve /path/to/project
```

For Cursor and other stdio MCP clients (note the required
`"type": "stdio"`) see [docs/cursor.md](docs/cursor.md).

The index lives in the user cache dir
(`~/Library/Caches/kartograf/<project>-<hash>/index.db` on macOS,
`~/.cache/...` on Linux) — a derived artifact, never committed. On a
schema version change the database is silently rebuilt.

Reference numbers on a PHP monolith (~79k files incl. vendor, ~885k
symbols): cold index ~19s (bulk mode: batched inserts, indexes and FTS
built once after the load), warm run ~1.5s.

## MCP tools

| Tool | What it does |
|---|---|
| `search_symbols` | FTS over names/FQNs/docblocks (camelCase-aware), kind and path-prefix filters |
| `get_symbol` | Declaration by FQN (or name suffix): signature, doc, members, source |
| `find_references` | Every reference to a symbol: calls, new, type hints, instanceof, constants |
| `get_callers` | Who calls a method/function; class hierarchy is taken into account |
| `get_callees` | What a symbol calls or instantiates |
| `class_hierarchy` | Transitive ancestors and descendants (interface implementations) |
| `file_outline` | Symbols declared in a file |
| `explore` | One-shot overview: declaration + source, callers, callees, hierarchy, reference count |
| `find_dangling` | Under an FQN prefix: names referenced but declared nowhere, and declarations nothing refers to — a chart's values keys (`api#Values.`), environment variables (`env#`) |
| `impact` | Blast radius: transitive callers by depth + affected test files |
| `search_code` | Full-text search over file contents: string literals, SQL, config keys |
| `project_map` | Routes (with HTTP method and path: PHP `Route::`/`#[Route]`, Go net/http, gorilla/mux, chi, gin, echo, Express), commands and SQL strings written in source, without running the app; `pathPrefix` narrows it to one project |
| `get_task_context` | Handoff note for a branch (skip when `<kartograf_task>` for it is already in the chat) |
| `put_task_context` | Write that handoff when work pauses, so a later chat can resume it (8 KiB; a blank body deletes it) |
| `list_task_contexts` | Other branches that have a handoff |
| `find_task` | Branches whose names match a task id, including nested repositories |
| `branch_changes` | Files and symbols a branch changed since the default branch, for work that has no handoff |
| `branch_impact` | What a branch can break: the symbols its diff touches (by changed lines; uncommitted edits included for the checked-out branch), their callers outside the change by distance, and affected tests |

Edges with `resolved=false` are heuristic (calls via `parent::`,
inferred receiver types, global function fallback); exact edges follow
the language's name-resolution rules using the file's import map and
namespace. TypeScript `export { Name } from` and `export * from` are
followed for a few hops, so a call imported through an `index.ts`
barrel joins the file that defines the name. Every edge carries
`source`: `ast` (file-local extraction), `phpstan` or `go-types`
(enrichment layer).

What works without the enrichment layer:

| Tool | AST only | with `enrich` |
|------|----------|---------------|
| `search_symbols`, `file_outline`, `get_symbol` | ✅ | ✅ |
| `class_hierarchy` | ✅ PHP/TS; Go lacks `implements` | ✅ |
| `find_references` | ⚠️ partial for dynamic calls | ✅ |
| `get_callees` | ⚠️ low resolved % in untyped PHP | ✅ |
| `get_callers` (PHP interface/DI call sites) | ❌ mostly heuristic | ✅ |

For PHP projects `kartograf enrich php` is effectively required for
call-graph queries, not an optional nicety — `serve` warns when it is
missing, and `get_callers`, `get_callees`, `find_references` and
`explore` say so in `notice` instead of returning a quiet empty list.

## Task context

A handoff note per git branch lets a new chat resume work days later:
what the task was, what changed (key files and symbols), which
decisions were made and why, what is left, and how to verify. The
agent writes it when work pauses, not on every turn. One note is at
most 8 KiB. Paths named in the note that were committed afterwards
come back as `staleFiles`, so a later chat can see the code has moved.

When the served root is a folder of repositories and not a checkout
itself, the note tools take `repo`: the directory the agent works in,
or any path inside the repository. Without it the error lists the
repositories to choose from; a root with a single repository below it
needs no `repo` at all.

Notes live under the repository's common git directory
(`<git-common-dir>/kartograf/context/`), outside the working tree and
outside the index database, so `git checkout` and `index --rebuild`
leave them in place. Notes stay local to the clone; linked worktrees
of the same repository share them.

Call `get_task_context` only when no `<kartograf_task>` block for that
branch is already in the conversation. Follow-ups often arrive on a
new branch: `list_task_contexts` (and the `<kartograf_tasks>` list the
Claude Code hook adds on the first prompt of a session) names the
older notes. When the user names a task id instead of a branch,
`find_task` locates the branch; a nested repository comes back as
`repo` and is passed through to the other task tools. Each repository
can set `task.branch` in `.kartograf.yml` (see below); otherwise the
branch name only has to contain the id. A detached HEAD is stored as `HEAD@<sha>`. The Claude
Code hook and, after `kartograf install cursor`, Cursor's
beforeSubmitPrompt hook inject the current branch's note once per
session and do not repeat it. Checking out another branch in that
same chat shows the new branch's note once. The Claude Code Stop hook, and the same hook after
`kartograf install codex`, asks for the note once, at the end of a
turn, when the branch has moved and the note is missing or stale.
Codex must trust the new hook (`/hooks`) and have `features.hooks`
enabled.

## Enrichment layer

`kartograf enrich` adds edges from full type-inference tools. They are
stored in `.kartograf/enrich.<source>.jsonl` at the project root
(commit it or gitignore it — your choice) and are re-imported
automatically by `index`/`serve` whenever the file changes; deleting
the file retires its edges.

The indexed root may be a workspace of many repositories (`kartograf
serve ~/projects`): every nested `<repo>/.kartograf/enrich.*.jsonl` is
discovered and imported too, with tool-reported paths resolved
relative to the repository that owns the file — two Go services with an
identical `internal/config/config.go` never get mixed up. Run `enrich`
inside each repository as usual; the workspace index picks the files
up on its next refresh. In a workspace, the first path segment of every
result is the repository directory, and `pathPrefix` (on
`search_symbols`, `search_code` and the graph tools) narrows a query to
one repository.

- `kartograf enrich go` — in-process go/packages + go/types pass:
  exact calls (interface calls, fields typed in other files) and
  structural `implements` edges (Go interface hierarchy is impossible
  to derive from single-file AST).
- `kartograf enrich php` — scaffolds a PHPStan rule into
  `.kartograf/phpstan/` and runs `vendor/bin/phpstan` with the
  project's own config. Edges travel as pseudo-errors with the
  identifier `kartograf.edge` through the JSON output, so PHPStan's
  result cache makes repeat runs incremental. Resolves calls through
  untyped properties (types inferred from constructors). If PHP is not
  available locally, run phpstan wherever it works and import with
  `kartograf enrich import <file> --source phpstan` (container paths
  are mapped automatically).

### Enrich in Docker / CI

If PHP only runs in a container, generate the config locally, run
PHPStan where PHP lives, and import the result:

```sh
kartograf enrich php --skip-run /path/to/project   # scaffold .kartograf/phpstan/ only
docker compose exec app php vendor/bin/phpstan analyse \
  -c .kartograf/phpstan/kartograf.neon \
  --autoload-file .kartograf/phpstan/KartografExportRule.php \
  --error-format json --memory-limit 4G > /tmp/phpstan.json
kartograf enrich php --from-json /tmp/phpstan.json /path/to/project
```

Container paths in the JSONL are mapped onto indexed files
automatically (longest-suffix match).

Re-runs are incremental for free: edges ride PHPStan's result cache,
so only changed files are re-analysed (~20s warm on a 79k-file
monolith vs minutes cold). The JSONL is rewritten wholesale on each
run — replace semantics, no merging.

Commit the JSONL to share resolved call graphs with the whole team
(and CI agents), or gitignore `.kartograf/` and re-run `enrich` after
big changes — both work, `index`/`serve` auto-import on file change
either way. The file starts with the commit it was built from. Graph
tools then say when the checkout has moved on, so a call list is not
silently from another revision.

### Performance expectations

grep wins on raw text; kartograf wins on graph semantics:

| Task | grep/rg | kartograf |
|------|---------|-----------|
| text search | ~0.06s | ~ms (`search_symbols`, warm) |
| find usages of a class | hundreds of noisy text matches | typed edges with kind + resolution |
| who calls this method | impractical | `get_callers` ~ms (PHP needs enrich) |
| first response after MCP start | — | <1s on an 80k-file repo (index refresh runs in background) |

## Project config — `.kartograf.yml` (optional)

```yaml
include: []        # directories to index (default: the whole root)
exclude: []        # extra gitignore-style patterns
vendor: index      # index (default, flagged as vendor) | skip
task:
  branch: "feature/{id}-"   # optional; how a task id sits in branch names.
                             # empty = the branch name contains the id
enrich:
  url: "https://example.com/kartograf/{commit}/enrich.phpstan.jsonl"
                             # optional; download a PHPStan graph built in CI
                             # when this checkout has none for its commit
stats:
  dollars_per_million: 3     # optional; price used by `kartograf stats`
```

The project's `.gitignore` is respected; vendor/node_modules are
indexed bypassing gitignore and flagged as vendor.

## Architecture

- `internal/core/model` — language-agnostic model: `Symbol`, `Import`,
  `Ref`, `FileIndex`. Symbol IDs are global and deterministic:
  `php:App\Service\Foo::bar()`, `go:module/pkg.Type.Method()`,
  `ts:src/api/client#ApiClient.get()` (module = file path).
- `internal/core/lang` — language adapter contract + registry.
- `internal/core/indexer` — gitignore-aware walk, worker pool,
  change detection.
- `internal/core/store` — SQLite schema, bulk/incremental writers,
  FTS.
- `internal/core/query` — read side: search, lookups, graph
  traversals.
- `internal/lang/php`, `internal/lang/golang`, `internal/lang/ts` —
  tree-sitter adapters.
- `internal/lang/helm` — Helm chart adapter (text/template parser and
  yaml.v3, no tree-sitter).
- `internal/lang/gitlabci` — GitLab CI adapter (yaml.v3).
- `internal/lang/toml` — TOML config keys, read line by line.
- `internal/lang/sqlref`, `internal/lang/sql` — tables named by SQL in
  source strings and in `.sql` files.
- `internal/enrich` — go/types and PHPStan enrichment.
- `internal/mcpserver` — MCP tools over the query engine.
- `internal/taskctx` — per-branch working notes, outside the index.

Files with syntax errors are parsed best-effort and flagged
`hasErrors` (tree-sitter error recovery).

## Documentation

- [docs/install-prompt.md](docs/install-prompt.md) — AI agent install instructions
- [docs/cursor.md](docs/cursor.md) — Cursor MCP setup (`type: stdio`, troubleshooting)
- [docs/PUBLISHING.md](docs/PUBLISHING.md) — MCP bundle, MCP registry and catalog listings

## Grammar debugging

```sh
kartograf parse-tree file.php   # raw tree-sitter CST (hidden command)
```
