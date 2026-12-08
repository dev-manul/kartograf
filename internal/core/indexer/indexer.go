// Package indexer walks a project tree, runs language adapters over
// changed files and persists results into the store. Incrementality is
// content-hash based: unchanged files are never re-extracted, files
// gone from disk are removed from the index.
package indexer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-billy/v5/osfs"
	gitignore "github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"gopkg.in/yaml.v3"

	"github.com/dev-manul/kartograf/internal/core/config"
	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/store"
)

type Options struct {
	Root  string // absolute project root
	Store *store.Store
	Cfg   config.Config
	// Force re-extracts every file regardless of stored hashes.
	Force bool
	// Log, when set, receives progress lines.
	Log func(format string, args ...any)
}

type Stats struct {
	Scanned   int // candidate files seen on disk
	Indexed   int // extracted and (re)written
	Unchanged int
	Removed   int // present in DB, gone from disk
	Symbols   int // symbols written this run
	ParseErr  int // files indexed best-effort due to parse errors
	Duration  time.Duration
}

type entry struct {
	rel     string // root-relative, forward slashes
	vendor  bool
	size    int64
	mtimeNs int64
}

type result struct {
	entry
	unchanged bool
	touch     bool // unchanged content but stale stat info in DB
	data      store.FileData
	err       error
}

// Run indexes the project incrementally and returns run statistics.
func Run(opts Options) (*Stats, error) {
	start := time.Now()
	logf := opts.Log
	if logf == nil {
		logf = func(string, ...any) {}
	}

	known, err := opts.Store.FileStates()
	if err != nil {
		return nil, err
	}

	entries, scope, err := collect(opts.Root, opts.Cfg)
	if err != nil {
		return nil, err
	}
	stats := &Stats{Scanned: len(entries)}
	logf("scanning %d files", len(entries))

	jobs := make(chan entry)
	results := make(chan result, 64)

	var wg sync.WaitGroup
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range jobs {
				results <- process(opts, known, scope, e)
			}
		}()
	}
	go func() {
		for _, e := range entries {
			jobs <- e
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	// A fresh database takes the bulk path: secondary indexes and FTS
	// are built once after the load instead of per row.
	var w *store.Writer
	if len(known) == 0 {
		w, err = opts.Store.BeginBulkWrite()
	} else {
		w, err = opts.Store.BeginWrite()
	}
	if err != nil {
		return nil, err
	}
	defer w.Rollback()

	seen := make(map[string]bool, len(entries))
	var firstErr error
	for r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", r.rel, r.err)
			}
			continue
		}
		seen[r.rel] = true
		if r.unchanged {
			stats.Unchanged++
			if r.touch {
				if err := w.TouchFile(r.rel, r.size, r.mtimeNs); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := w.ReplaceFile(r.data); err != nil {
			return nil, fmt.Errorf("%s: %w", r.rel, err)
		}
		stats.Indexed++
		stats.Symbols += len(r.data.FI.Symbols)
		if r.data.FI.HasErrors {
			stats.ParseErr++
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}

	for path := range known {
		if !seen[path] {
			if err := w.DeleteFile(path); err != nil {
				return nil, err
			}
			stats.Removed++
		}
	}

	if err := w.Commit(); err != nil {
		return nil, err
	}
	stats.Duration = time.Since(start)
	return stats, nil
}

func process(opts Options, known map[string]store.FileMeta, scope lang.ExtractOptions, e entry) result {
	prev, ok := known[e.rel]
	// Stat fast path: same size and mtime as last time — assume
	// unchanged without reading the file (same trade-off git makes).
	if ok && !opts.Force && prev.Size == e.size && prev.MtimeNs == e.mtimeNs {
		return result{entry: e, unchanged: true}
	}
	data, err := os.ReadFile(filepath.Join(opts.Root, filepath.FromSlash(e.rel)))
	if err != nil {
		return result{entry: e, err: err}
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	if ok && !opts.Force && prev.Hash == hash {
		// Content identical, only stat info drifted (branch switch and
		// back): refresh it so future runs stay on the fast path.
		return result{entry: e, unchanged: true, touch: true}
	}
	adapter := lang.Resolve(e.rel, scope)
	if adapter == nil {
		return result{entry: e, err: fmt.Errorf("no language adapter")}
	}
	// Vendor code is indexed shallow: declarations and hierarchy only,
	// its internal call graph is noise.
	scope.SkipRefs = e.vendor
	fi, err := adapter.ExtractFile(e.rel, data, scope)
	if err != nil {
		return result{entry: e, err: err}
	}
	return result{entry: e, data: store.FileData{
		FI:      fi,
		Hash:    hash,
		Size:    int64(len(data)),
		MtimeNs: e.mtimeNs,
		Vendor:  e.vendor,
		Indexed: time.Now().Unix(),
	}}
}

// collect walks the project and returns candidate files plus the
// module and chart maps (dir -> name from the go.mod, package.json and
// Chart.yaml files met on the way).
// Non-vendor paths respect .gitignore (all nested files) plus config
// excludes; vendor directories bypass gitignore (they are usually
// ignored) and are included or skipped wholesale per config.
func collect(root string, cfg config.Config) ([]entry, lang.ExtractOptions, error) {
	var none lang.ExtractOptions
	matcher := Matcher(root, cfg)

	roots := cfg.Include
	if len(roots) == 0 {
		roots = []string{"."}
	}

	var entries []entry
	modules := map[string]string{}
	charts := map[string]string{}
	for _, r := range roots {
		base := filepath.Join(root, filepath.FromSlash(r))
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if rel == "." {
				return nil
			}
			vendor := inVendor(rel)
			if d.IsDir() {
				if d.Name() == ".git" {
					return filepath.SkipDir
				}
				if vendor {
					if cfg.Vendor == "skip" {
						return filepath.SkipDir
					}
					return nil
				}
				if matcher.Match(strings.Split(rel, "/"), true) {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Name() == "go.mod" && !vendor {
				if mod := readModulePath(path); mod != "" {
					modules[filepath.ToSlash(filepath.Dir(rel))] = mod
				}
				return nil
			}
			if d.Name() == "package.json" && !vendor {
				if name := readPackageName(path); name != "" {
					modules[filepath.ToSlash(filepath.Dir(rel))] = name
				}
				return nil
			}
			if d.Name() == "Chart.yaml" && !vendor {
				charts[filepath.ToSlash(filepath.Dir(rel))] = readChartName(path)
			}
			if lang.ForPath(rel) == nil {
				return nil
			}
			if !vendor && matcher.Match(strings.Split(rel, "/"), false) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			entries = append(entries, entry{
				rel:     rel,
				vendor:  vendor,
				size:    info.Size(),
				mtimeNs: info.ModTime().UnixNano(),
			})
			return nil
		})
		if err != nil {
			return nil, none, err
		}
	}
	// Scoped adapters can only answer once the whole tree is known:
	// the Chart.yaml that makes a file theirs may be met after it.
	scope := lang.ExtractOptions{Modules: modules, Charts: charts, Pipelines: pipelines(root, entries)}
	kept := entries[:0]
	for _, e := range entries {
		if lang.Resolve(e.rel, scope) == nil {
			continue
		}
		kept = append(kept, e)
	}
	return kept, scope, nil
}

// ciEntry is the file a GitLab pipeline starts from.
const ciEntry = ".gitlab-ci.yml"

// pipelines finds CI configuration among the candidates: every entry
// file and, transitively, the files it includes with `local:`. The
// result maps each file to the directory of its pipeline.
func pipelines(root string, entries []entry) map[string]string {
	out := map[string]string{}
	var queue []string
	for _, e := range entries {
		if !e.vendor && filepath.Base(e.rel) == ciEntry {
			out[e.rel] = filepath.ToSlash(filepath.Dir(e.rel))
			queue = append(queue, e.rel)
		}
	}
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		dir := out[file]
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			continue
		}
		for _, pattern := range localIncludes(data) {
			// GitLab resolves local includes from the repository root,
			// with or without a leading slash.
			pattern = strings.TrimPrefix(pattern, "/")
			if dir != "." {
				pattern = dir + "/" + pattern
			}
			match := globRegexp(pattern)
			for _, e := range entries {
				if _, seen := out[e.rel]; !seen && !e.vendor && match.MatchString(e.rel) {
					out[e.rel] = dir
					queue = append(queue, e.rel)
				}
			}
		}
	}
	return out
}

// localIncludes lists the `include: local:` paths of a CI file, in any
// of the shapes GitLab accepts: a string, a list of strings, or
// mappings with a `local` key.
func localIncludes(data []byte) []string {
	var doc struct {
		Include yaml.Node `yaml:"include"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var out []string
	for dec.Decode(&doc) == nil {
		var visit func(n *yaml.Node)
		visit = func(n *yaml.Node) {
			switch n.Kind {
			case yaml.ScalarNode:
				if strings.HasSuffix(n.Value, ".yml") || strings.HasSuffix(n.Value, ".yaml") {
					if !strings.Contains(n.Value, "://") {
						out = append(out, n.Value)
					}
				}
			case yaml.SequenceNode:
				for _, c := range n.Content {
					visit(c)
				}
			case yaml.MappingNode:
				for i := 0; i+1 < len(n.Content); i += 2 {
					if n.Content[i].Value == "local" {
						visit(n.Content[i+1])
					}
				}
			}
		}
		visit(&doc.Include)
		doc.Include = yaml.Node{}
	}
	return out
}

// globRegexp compiles a path pattern with `*` (within a directory) and
// `**` (across directories).
func globRegexp(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch {
		case strings.HasPrefix(pattern[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(pattern[i:], "**"):
			b.WriteString(".*")
			i++
		case pattern[i] == '*':
			b.WriteString("[^/]*")
		default:
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// readChartName extracts the top-level "name" from a Chart.yaml.
func readChartName(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "name:"); ok {
			return strings.Trim(strings.TrimSpace(rest), `"'`)
		}
	}
	return ""
}

// readPackageName extracts the "name" field from a package.json.
func readPackageName(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var pkg struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return ""
	}
	return pkg.Name
}

// readModulePath extracts the module path from a go.mod file.
func readModulePath(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

// Matcher combines the project's .gitignore hierarchy with extra
// exclude patterns from config. Gitignore read failures are not fatal:
// the index just gets a few extra files.
func Matcher(root string, cfg config.Config) gitignore.Matcher {
	var patterns []gitignore.Pattern
	if ps, err := gitignore.ReadPatterns(osfs.New(root), nil); err == nil {
		patterns = ps
	}
	return gitignore.NewMatcher(append(patterns, excludePatterns(cfg)...))
}

// ExcludeMatcher applies only the config exclude patterns. Reading the
// .gitignore hierarchy costs a full tree scan (seconds on a large
// workspace); callers that walk directories themselves and do not need
// .gitignore semantics use this instead.
func ExcludeMatcher(cfg config.Config) gitignore.Matcher {
	return gitignore.NewMatcher(excludePatterns(cfg))
}

func excludePatterns(cfg config.Config) []gitignore.Pattern {
	patterns := make([]gitignore.Pattern, 0, len(cfg.Exclude))
	for _, p := range cfg.Exclude {
		patterns = append(patterns, gitignore.ParsePattern(p, nil))
	}
	return patterns
}

// inVendor reports whether any path component is a dependency dir.
func inVendor(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if config.VendorDirNames[part] {
			return true
		}
	}
	return false
}
