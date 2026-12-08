// Package php is the PHP language adapter: tree-sitter based extraction
// of symbols, imports and inheritance facts from PHP source files.
package php

import (
	"fmt"
	"regexp"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	tree_sitter_php "github.com/tree-sitter/tree-sitter-php/bindings/go"

	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/model"
	"github.com/dev-manul/kartograf/internal/lang/envref"
	"github.com/dev-manul/kartograf/internal/lang/sqlref"
)

const langID = "php"

// envReads are the ways PHP code names an environment variable.
var envReads = []*regexp.Regexp{
	regexp.MustCompile(`\b(?:getenv|env)\(\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]`),
	regexp.MustCompile(`\$_ENV\[\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]\s*\]`),
}

// Adapter implements lang.Language for PHP.
type Adapter struct {
	ts *tree_sitter.Language
}

func New() *Adapter {
	return &Adapter{ts: tree_sitter.NewLanguage(tree_sitter_php.LanguagePHP())}
}

// Register installs the adapter into the global registry.
func Register() { lang.Register(New()) }

func (a *Adapter) ID() string           { return langID }
func (a *Adapter) Extensions() []string { return []string{".php"} }

// Parse returns the raw tree-sitter tree; the caller must Close() it.
// Exposed for debugging (parse-tree command).
func (a *Adapter) Parse(src []byte) (*tree_sitter.Tree, error) {
	p := tree_sitter.NewParser()
	defer p.Close()
	if err := p.SetLanguage(a.ts); err != nil {
		return nil, fmt.Errorf("php: set language: %w", err)
	}
	tree := p.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("php: parse failed")
	}
	return tree, nil
}

func (a *Adapter) ExtractFile(path string, src []byte, opts lang.ExtractOptions) (*model.FileIndex, error) {
	tree, err := a.Parse(src)
	if err != nil {
		return nil, err
	}
	defer tree.Close()

	e := &extractor{
		src:      src,
		fi:       &model.FileIndex{Path: path, Lang: langID},
		skipRefs: opts.SkipRefs,
		refSeen:  map[model.Ref]bool{},
	}
	root := tree.RootNode()
	e.fi.HasErrors = root.HasError()
	e.walkScope(root, newScope(""))
	// After the walk: a read is attributed to the symbol around it.
	if !opts.SkipRefs {
		envref.Attach(e.fi, src, envReads)
		sqlref.Attach(e.fi, src)
	}
	return e.fi, nil
}
