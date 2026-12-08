// Package toml is the TOML configuration adapter: the keys of a config
// file and the environment variables substituted into them.
//
// Config files are routinely templates — `Addr = ${NATS_SERVERS:-[...]}`
// is not valid TOML until the variable is expanded — so the file is
// read line by line (table headers and `key = value`), not parsed.
//
// FQN: `<file path without extension>#<table>.<key>`.
package toml

import (
	"path"
	"regexp"
	"strings"

	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/model"
	"github.com/dev-manul/kartograf/internal/lang/envref"
)

const langID = "toml"

// Adapter implements lang.Language for TOML files.
type Adapter struct{}

func New() *Adapter { return &Adapter{} }

// Register installs the adapter into the global registry.
func Register() { lang.Register(New()) }

func (a *Adapter) ID() string           { return langID }
func (a *Adapter) Extensions() []string { return []string{".toml"} }

var (
	tableLine = regexp.MustCompile(`^\s*\[\[?\s*([^\]]+?)\s*\]\]?\s*(#.*)?$`)
	keyLine   = regexp.MustCompile(`^\s*("[^"]+"|'[^']+'|[A-Za-z0-9_.-]+)\s*=`)
	// envReads is shell-style substitution: ${NAME}, ${NAME:-default}.
	envReads = []*regexp.Regexp{regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)`)}
)

func (a *Adapter) ExtractFile(p string, src []byte, opts lang.ExtractOptions) (*model.FileIndex, error) {
	fi := &model.FileIndex{Path: p, Lang: langID}
	base := strings.TrimSuffix(p, path.Ext(p)) + "#"
	table := ""
	last := -1 // index of the key whose value may continue on the next lines
	closeKey := func(endLine int) {
		if last >= 0 {
			fi.Symbols[last].Range.EndLine = endLine
			last = -1
		}
	}
	lines := strings.Split(string(src), "\n")
	lastContent := 0
	for i, l := range lines {
		ln := i + 1
		trimmed := strings.TrimSpace(l)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if m := tableLine.FindStringSubmatch(l); m != nil && !strings.Contains(l, "=") {
			closeKey(lastContent)
			table = m[1]
			lastContent = ln
			continue
		}
		if m := keyLine.FindStringSubmatch(l); m != nil {
			closeKey(lastContent)
			key := strings.Trim(m[1], `"'`)
			fqn := base + key
			if table != "" {
				fqn = base + table + "." + key
			}
			name := key
			if dot := strings.LastIndexByte(name, '.'); dot >= 0 && dot < len(name)-1 {
				name = name[dot+1:]
			}
			sig := trimmed
			if len(sig) > 120 {
				sig = sig[:120] + "…"
			}
			fi.Symbols = append(fi.Symbols, model.Symbol{
				ID:        langID + ":" + fqn,
				Lang:      langID,
				Kind:      model.KindProperty,
				Name:      name,
				FQN:       fqn,
				File:      p,
				Range:     model.Range{StartLine: ln, StartCol: 1, EndLine: ln, EndCol: 1},
				Signature: sig,
			})
			last = len(fi.Symbols) - 1
		}
		lastContent = ln
	}
	closeKey(lastContent)
	if !opts.SkipRefs {
		envref.Attach(fi, src, envReads)
	}
	return fi, nil
}
