// Package lang defines the language adapter contract and the adapter
// registry. The core (indexer, storage, MCP server) talks to languages
// exclusively through this interface.
package lang

import (
	"path/filepath"
	"strings"

	"github.com/dev-manul/kartograf/internal/core/model"
)

// ExtractOptions tunes per-file extraction.
type ExtractOptions struct {
	// SkipRefs disables reference/call-edge extraction (symbols and
	// inheritance only). Used for vendor code: its declarations are
	// needed to resolve project hierarchies, but its internal call
	// graph is noise.
	SkipRefs bool
	// Modules maps root-relative directories to module/package names
	// (Go: go.mod roots -> module path; later TS: package.json roots).
	// Adapters use it to build import-path based FQNs.
	Modules map[string]string
	// Charts maps root-relative directories that hold a Chart.yaml to
	// the chart name. Kept apart from Modules: a chart directory is not
	// a package root for the code that may live next to it.
	Charts map[string]string
	// Pipelines maps CI configuration files (the entry file and what it
	// includes locally) to the directory of the pipeline they belong
	// to. Included files are ordinary YAML by name; only the entry file
	// says they are CI.
	Pipelines map[string]string
}

// Language is implemented once per supported language (php, ts, go, ...).
type Language interface {
	// ID is the stable language identifier used in symbol IDs ("php").
	ID() string
	// Extensions lists file extensions handled by this adapter,
	// with leading dot (".php").
	Extensions() []string
	// ExtractFile parses src and returns the normalized file index.
	// path is used only for reporting; implementations must not read
	// from disk.
	ExtractFile(path string, src []byte, opts ExtractOptions) (*model.FileIndex, error)
}

// Scoped is implemented by adapters whose extensions are shared with
// files they have no business with (".yaml" is a Helm values file only
// inside a chart). The indexer asks it before taking a file in.
type Scoped interface {
	Owns(path string, opts ExtractOptions) bool
}

// registry maps an extension to its adapters in registration order.
// Several adapters may share one (".yaml" is a Helm values file and a
// CI configuration); all but at most one of them are Scoped.
var registry = map[string][]Language{}

// Register makes an adapter available to the core. Called from the
// adapter's init() or explicitly at startup. Registering an adapter
// again replaces it.
func Register(l Language) {
	for _, ext := range l.Extensions() {
		ext = strings.ToLower(ext)
		replaced := false
		for i, have := range registry[ext] {
			if have.ID() == l.ID() {
				registry[ext][i] = l
				replaced = true
			}
		}
		if !replaced {
			registry[ext] = append(registry[ext], l)
		}
	}
}

// ForPath reports whether any adapter handles the file's extension,
// returning the first one. It is the cheap candidate check; Resolve
// picks the adapter that actually extracts the file.
func ForPath(path string) Language {
	if ls := registry[strings.ToLower(filepath.Ext(path))]; len(ls) > 0 {
		return ls[0]
	}
	return nil
}

// Resolve returns the adapter that extracts the file: the first one
// registered for its extension that is not Scoped, or owns the path.
func Resolve(path string, opts ExtractOptions) Language {
	for _, l := range registry[strings.ToLower(filepath.Ext(path))] {
		if s, ok := l.(Scoped); !ok || s.Owns(path, opts) {
			return l
		}
	}
	return nil
}
