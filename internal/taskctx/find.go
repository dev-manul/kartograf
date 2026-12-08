package taskctx

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/dev-manul/kartograf/internal/core/config"
)

// TaskMatch is one branch whose name matches a task id.
type TaskMatch struct {
	Repo    string // root-relative repository directory; empty at the serve root
	Branch  string
	HasNote bool
	Preview string
}

// FindTask searches git repositories under root for branches that
// match id. Each repository uses its own .kartograf.yml task.branch
// template when set; otherwise a branch matches when its name contains
// the id.
func FindTask(root, id string) ([]TaskMatch, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("task context: empty task id")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	repos, err := gitRepos(root)
	if err != nil {
		return nil, err
	}
	var out []TaskMatch
	for _, repo := range repos {
		cfg, err := config.Load(repo)
		if err != nil {
			return nil, err
		}
		branches, err := localBranches(repo)
		if err != nil {
			continue // not a usable checkout
		}
		rel, err := filepath.Rel(root, repo)
		if err != nil {
			return nil, err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			rel = ""
		}
		for _, branch := range branches {
			if !branchMatches(cfg.Task.Branch, branch, id) {
				continue
			}
			note, err := Get(repo, branch)
			if err != nil {
				return nil, err
			}
			out = append(out, TaskMatch{
				Repo:    rel,
				Branch:  branch,
				HasNote: strings.TrimSpace(note.Body) != "",
				Preview: preview(note.Body),
			})
			if len(out) == 20 {
				return out, nil
			}
		}
	}
	return out, nil
}

func branchMatches(template, branch, id string) bool {
	if template == "" {
		return strings.Contains(strings.ToLower(branch), strings.ToLower(id))
	}
	return strings.Contains(branch, strings.ReplaceAll(template, "{id}", id))
}

func localBranches(repo string) ([]string, error) {
	out, err := git(repo, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, err
	}
	var branches []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			branches = append(branches, line)
		}
	}
	return branches, nil
}

// gitRepos returns repositories under root, including root when it is
// one. Vendor and dot-directories are skipped; a directory named .git
// marks its parent as a repository.
func gitRepos(root string) ([]string, error) {
	var repos []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			return filepath.SkipDir
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if name == ".git" {
			repos = append(repos, filepath.Dir(path))
			return filepath.SkipDir
		}
		if path != root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules") {
			return filepath.SkipDir
		}
		return nil
	})
	return repos, err
}

// Repo resolves the repository a tool call is about. rel is what the
// caller knows: a root-relative directory from FindTask, an absolute
// path, or any directory inside the repository (the agent's working
// directory) — the enclosing checkout is used. An empty rel is the
// serve root; when the root is a workspace of several repositories and
// not a checkout itself, the error names them so the caller can retry.
func Repo(root, rel string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	rel = strings.TrimSpace(rel)
	if filepath.IsAbs(rel) {
		inside, err := filepath.Rel(root, filepath.Clean(rel))
		if err != nil {
			return "", fmt.Errorf("task context: repo %q escapes the project", rel)
		}
		rel = inside
	}
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	if rel == "" || rel == "." {
		if isCheckout(root) {
			return root, nil
		}
		return workspaceRepo(root)
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) || filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("task context: repo %q escapes the project", rel)
	}
	for dir := filepath.Join(root, cleaned); ; dir = filepath.Dir(dir) {
		if isCheckout(dir) {
			return dir, nil
		}
		if dir == root || len(dir) <= len(root) {
			return "", fmt.Errorf("task context: %s is not a git repository", rel)
		}
	}
}

func isCheckout(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil && (info.IsDir() || info.Mode().IsRegular())
}

// workspaceRepo picks the repository for a call that named none while
// the serve root is not a checkout: the only one below it, or an error
// that lists the candidates.
func workspaceRepo(root string) (string, error) {
	repos, err := gitRepos(root)
	if err != nil {
		return "", err
	}
	switch len(repos) {
	case 0:
		return root, nil // let git report that this is not a repository
	case 1:
		return repos[0], nil
	}
	const shown = 30
	names := make([]string, 0, shown)
	for _, r := range repos {
		if len(names) == shown {
			break
		}
		if name, err := filepath.Rel(root, r); err == nil {
			names = append(names, filepath.ToSlash(name))
		}
	}
	more := ""
	if len(repos) > shown {
		more = fmt.Sprintf(" and %d more", len(repos)-shown)
	}
	return "", fmt.Errorf("task context: the project root holds %d git repositories and is not one itself; "+
		"pass repo — the directory you are working in (a path inside the repository also works): %s%s",
		len(repos), strings.Join(names, ", "), more)
}
