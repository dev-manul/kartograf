// Package helm is the Helm chart adapter: named templates, values keys
// and the references between them.
//
// Unlike the other adapters it does not use tree-sitter: template
// files are not valid YAML, so they go through text/template/parse
// (the parser Helm itself uses) and values files through yaml.v3.
//
// FQNs:
//   - named template: `nats.fullname()` — the name is global, exactly
//     as Helm resolves it, so an include in one chart joins a define in
//     a library chart;
//   - values key: `<chart dir>#Values.app.replicaCount`, one
//     declaration per values file that sets the key;
//   - manifest: `<template path without extension>#Deployment`, the
//     enclosing symbol of everything a YAML document references.
package helm

import (
	"path"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dev-manul/kartograf/internal/core/lang"
	"github.com/dev-manul/kartograf/internal/core/model"
)

const langID = "helm"

// Adapter implements lang.Language and lang.Scoped for Helm charts.
type Adapter struct{}

func New() *Adapter { return &Adapter{} }

// Register installs the adapter into the global registry.
func Register() { lang.Register(New()) }

func (a *Adapter) ID() string { return langID }

// Extensions are shared with plenty of unrelated files; Owns narrows
// them to files that belong to a chart.
func (a *Adapter) Extensions() []string { return []string{".yaml", ".yml", ".tpl", ".txt"} }

// Owns reports whether the file is a part of a chart this adapter
// extracts: Chart.yaml, a template or a values file.
func (a *Adapter) Owns(p string, opts lang.ExtractOptions) bool {
	kind, _ := classify(p, opts.Charts)
	return kind != fileOther
}

func (a *Adapter) ExtractFile(p string, src []byte, opts lang.ExtractOptions) (*model.FileIndex, error) {
	fi := &model.FileIndex{Path: p, Lang: langID}
	kind, root := classify(p, opts.Charts)
	switch kind {
	case fileChart:
		extractChart(fi, src)
	case fileTemplate:
		extractTemplate(fi, string(src), chartPrefix(root, opts.Charts), opts.SkipRefs)
	case fileValues:
		extractValues(fi, src, chartPrefix(root, opts.Charts))
	}
	for i := range fi.Symbols {
		fi.Symbols[i].ID = langID + ":" + fi.Symbols[i].FQN
		fi.Symbols[i].Lang = langID
		fi.Symbols[i].File = p
	}
	return fi, nil
}

type fileKind int

const (
	fileOther fileKind = iota
	fileChart
	fileTemplate
	fileValues
)

// classify decides what a file is to its chart and returns the chart
// root directory.
func classify(p string, charts map[string]string) (fileKind, string) {
	root, ok := chartRoot(p, charts)
	if !ok {
		return fileOther, ""
	}
	rest := p
	if root != "." {
		rest = strings.TrimPrefix(p, root+"/")
	}
	ext := strings.ToLower(path.Ext(rest))
	isYAML := ext == ".yaml" || ext == ".yml"
	switch {
	case rest == "Chart.yaml":
		return fileChart, root
	case strings.HasPrefix(rest, "templates/"):
		return fileTemplate, root
	case isYAML && strings.HasPrefix(rest, "values/"):
		return fileValues, root
	case isYAML && !strings.Contains(rest, "/") && strings.HasPrefix(rest, "values"):
		return fileValues, root
	}
	return fileOther, ""
}

// chartRoot finds the directory of the chart that owns the file: the
// nearest ancestor with a Chart.yaml when the indexer supplied the
// chart map, a guess from the conventional layout otherwise (single
// file extraction, e.g. `kartograf outline`).
func chartRoot(p string, charts map[string]string) (string, bool) {
	if charts != nil {
		for dir := path.Dir(p); ; dir = path.Dir(dir) {
			if _, ok := charts[dir]; ok {
				return dir, true
			}
			if dir == "." || dir == "/" {
				return "", false
			}
		}
	}
	parts := strings.Split(p, "/")
	last := len(parts) - 1
	cut := -1
	for i := last - 1; i >= 0; i-- {
		if parts[i] == "templates" {
			cut = i
			break
		}
	}
	switch {
	case cut >= 0:
	case last >= 1 && parts[last-1] == "values":
		cut = last - 1
	case parts[last] == "Chart.yaml" || strings.HasPrefix(parts[last], "values"):
		cut = last
	default:
		return "", false
	}
	if cut == 0 {
		return ".", true
	}
	return strings.Join(parts[:cut], "/"), true
}

// chartPrefix is the chart part of a values FQN: the chart directory,
// or the chart name when the chart sits at the index root.
func chartPrefix(root string, charts map[string]string) string {
	if root != "." {
		return root
	}
	if name := charts["."]; name != "" {
		return name
	}
	return "chart"
}

// extractChart records chart dependencies as imports.
func extractChart(fi *model.FileIndex, src []byte) {
	var chart struct {
		Dependencies []struct {
			Name       string `yaml:"name"`
			Alias      string `yaml:"alias"`
			Repository string `yaml:"repository"`
		} `yaml:"dependencies"`
	}
	if err := yaml.Unmarshal(src, &chart); err != nil {
		fi.HasErrors = true
		return
	}
	for _, d := range chart.Dependencies {
		if d.Name == "" {
			continue
		}
		alias := d.Alias
		if alias == "" {
			alias = d.Name
		}
		fqn := d.Name
		if d.Repository != "" {
			fqn = strings.TrimSuffix(d.Repository, "/") + "/" + d.Name
		}
		fi.Imports = append(fi.Imports, model.Import{Alias: alias, FQN: fqn})
	}
}
