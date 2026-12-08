package taskctx

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const changedFileLimit = 30

// ChangedFiles lists files this branch changed relative to the
// repository's default branch (origin/HEAD, else main, else master).
// An empty branch means the checkout at root. The returned paths are
// relative to root.
func ChangedFiles(root, branch string) (base string, files []string, err error) {
	cur, err := CurrentBranch(root)
	if err != nil {
		return "", nil, err
	}
	if branch == "" {
		branch = cur
	}
	base, err = defaultBase(root)
	if err != nil {
		return "", nil, err
	}
	tip := branch
	if branch == cur || strings.HasPrefix(branch, "HEAD@") {
		tip = "HEAD"
	}
	out, err := git(root, "diff", "--name-only", "--relative", base+"..."+tip)
	if err != nil {
		return base, nil, err
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			files = append(files, line)
		}
	}
	return base, files, nil
}

// LineRange is an inclusive range of lines in the branch's version of
// a file.
type LineRange struct {
	Start, End int
}

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@`)

// ChangedLines lists, per file, the line ranges this branch changed
// relative to the default branch, in the branch's line numbers; for
// the checked-out branch uncommitted edits are included. A pure
// deletion is reported as the line it was removed before, so the
// symbol around it still counts as touched. Deleted files are left
// out: nothing of them remains to look up.
func ChangedLines(root, branch string) (base string, lines map[string][]LineRange, err error) {
	cur, err := CurrentBranch(root)
	if err != nil {
		return "", nil, err
	}
	if branch == "" {
		branch = cur
	}
	base, err = defaultBase(root)
	if err != nil {
		return "", nil, err
	}
	tip := branch
	if branch == cur || strings.HasPrefix(branch, "HEAD@") {
		tip = "HEAD"
	}
	args := []string{"diff", "--unified=0", "--no-color", "--no-ext-diff", "--relative", "--no-prefix"}
	if tip == "HEAD" {
		// The checked-out branch: compare the working tree, so edits
		// not committed yet count too.
		fork, err := git(root, "merge-base", base, "HEAD")
		if err != nil {
			return base, nil, err
		}
		args = append(args, fork)
	} else {
		args = append(args, base+"..."+tip)
	}
	out, err := git(root, args...)
	if err != nil {
		return base, nil, err
	}
	lines = map[string][]LineRange{}
	file := ""
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "+++ "):
			file = strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
			if file == "/dev/null" {
				file = ""
			}
		case strings.HasPrefix(line, "@@ ") && file != "":
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			start, _ := strconv.Atoi(m[1])
			count := 1
			if m[2] != "" {
				count, _ = strconv.Atoi(m[2])
			}
			end := start + count - 1
			if count == 0 {
				end = start + 1 // deletion between start and start+1
			}
			if start < 1 {
				start = 1
			}
			lines[file] = append(lines[file], LineRange{Start: start, End: end})
		}
	}
	return base, lines, nil
}

func defaultBase(root string) (string, error) {
	if s, err := git(root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil && s != "" {
		return s, nil
	}
	for _, name := range []string{"main", "master"} {
		if _, err := git(root, "rev-parse", "--verify", "--quiet", name); err == nil {
			return name, nil
		}
	}
	return "", fmt.Errorf("task context: no main or master branch to diff against")
}

// writeChangedFiles adds a short file list when the branch has no
// handoff, so a new chat can see what the work touched.
func writeChangedFiles(b *strings.Builder, root, branch string) {
	base, files, err := ChangedFiles(root, branch)
	if err != nil || len(files) == 0 {
		return
	}
	fmt.Fprintf(b, "<kartograf_branch base=%q>\n", base)
	b.WriteString("No handoff for this branch. Files it changed:\n")
	n := len(files)
	if n > changedFileLimit {
		n = changedFileLimit
	}
	for _, f := range files[:n] {
		fmt.Fprintf(b, "  - %s\n", f)
	}
	if len(files) > changedFileLimit {
		b.WriteString("  …\n")
	}
	b.WriteString("Call branch_changes for the symbols in these files.\n")
	b.WriteString("</kartograf_branch>\n")
}
