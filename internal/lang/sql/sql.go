// Package sql indexes .sql files — schema dumps and migrations — for
// the tables they create and touch, through the same scan the code
// adapters use for SQL in strings (internal/lang/sqlref).
package sql

import (
	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/model"
	"github.com/dev-manul/kartograf/internal/lang/sqlref"
)

const langID = "sql"

// maxScan keeps data dumps out: a file this large is rows, not schema.
const maxScan = 4 << 20

// Adapter implements lang.Language for SQL files.
type Adapter struct{}

func New() *Adapter { return &Adapter{} }

// Register installs the adapter into the global registry.
func Register() { lang.Register(New()) }

func (a *Adapter) ID() string           { return langID }
func (a *Adapter) Extensions() []string { return []string{".sql"} }

// ExtractFile declares the tables the file creates. Statements that
// read or write a table become edges from the file, unless the file is
// vendor code.
func (a *Adapter) ExtractFile(p string, src []byte, opts lang.ExtractOptions) (*model.FileIndex, error) {
	fi := &model.FileIndex{Path: p, Lang: langID}
	if len(src) > maxScan {
		return fi, nil
	}
	sqlref.Attach(fi, src)
	if opts.SkipRefs {
		fi.Refs = nil
	}
	return fi, nil
}
