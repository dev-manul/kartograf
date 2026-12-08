package mcpserver

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dev-manul/kartograf/internal/core/query"
	"github.com/dev-manul/kartograf/internal/taskctx"
)

const taskContextInstructions = "Task notes are a handoff so a new chat can resume the work days later. When you pause or finish work on a branch, call put_task_context once with: goal, what changed (key files and symbols), decisions and why, what is left, how to verify. Skip the call when that handoff would be unchanged, and do not mention it in the reply. If a kartograf_task block for this branch is already present, do not call get_task_context. If the user brings follow-ups and the current branch has no note, read the matching branch from kartograf_tasks or list_task_contexts before exploring the code. If the user names a task id rather than a branch, call find_task, then get_task_context or branch_changes with that repo and branch. If a kartograf_branch block lists files, call branch_changes for their symbols instead of rereading the branch. When the project root holds several repositories, pass repo to these tools: the directory you are working in."

type taskContextIn struct {
	Repo   string `json:"repo,omitempty" jsonschema:"repository the branch lives in: the directory you are working in or a repository from find_task (a path inside it also works). Omit when the project root is itself the repository"`
	Branch string `json:"branch,omitempty" jsonschema:"git branch; omit to use the branch checked out in the project root"`
}

type putTaskContextIn struct {
	Repo   string `json:"repo,omitempty" jsonschema:"repository the branch lives in: the directory you are working in or a repository from find_task (a path inside it also works). Omit when the project root is itself the repository"`
	Branch string `json:"branch,omitempty" jsonschema:"git branch; omit to use the branch checked out in the project root"`
	Body   string `json:"body" jsonschema:"handoff for a later chat: goal, what changed (files and symbols), decisions and why, what is left, how to verify. A blank body deletes the note"`
}

type taskContextOut struct {
	Branch     string   `json:"branch"`
	UpdatedAt  string   `json:"updatedAt,omitempty"`
	Body       string   `json:"body"`
	StaleFiles []string `json:"staleFiles,omitempty"`
}

type listTaskContextIn struct {
	Repo string `json:"repo,omitempty" jsonschema:"repository to list notes of: the directory you are working in (a path inside it also works). Omit when the project root is itself the repository"`
}

type taskContextSummary struct {
	Branch    string `json:"branch"`
	UpdatedAt string `json:"updatedAt"`
	Preview   string `json:"preview"`
}

type listTaskContextOut struct {
	Results []taskContextSummary `json:"results"`
}

func registerTaskContext(s *mcp.Server, q *query.Engine, root string) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "get_task_context",
		Description: "Load the handoff note for a git branch (current checkout when branch is omitted): " +
			"what was done, key files and symbols, decisions, and what is left. " +
			"Skip this call when a kartograf_task block for that branch is already in the conversation. " +
			"Pass branch to open a note from another branch listed in kartograf_tasks. " +
			"Pass repo when find_task returned a nested repository. " +
			"staleFiles lists paths from the note that were committed after it.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in taskContextIn) (*mcp.CallToolResult, taskContextOut, error) {
		dir, err := taskctx.Repo(root, in.Repo)
		if err != nil {
			return nil, taskContextOut{}, err
		}
		note, err := taskctx.Get(dir, in.Branch)
		if err != nil {
			return nil, taskContextOut{}, err
		}
		return nil, taskContextNote(dir, note), nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "put_task_context",
		Description: "Replace the handoff note for a git branch (current checkout when branch is omitted). " +
			"Call once when you pause or finish the work, so a new chat can resume it days later. " +
			"Cover goal, what changed (key files and symbols), decisions and why, what is left, and how to verify. " +
			"Skip the call when the handoff would be unchanged. Do not mention it in the reply. " +
			fmt.Sprintf("%d bytes max. A blank body deletes the note. Pass repo when the branch lives in a nested repository.", taskctx.MaxBody),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in putTaskContextIn) (*mcp.CallToolResult, taskContextOut, error) {
		dir, err := taskctx.Repo(root, in.Repo)
		if err != nil {
			return nil, taskContextOut{}, err
		}
		note, err := taskctx.Put(dir, in.Branch, in.Body)
		if err != nil {
			return nil, taskContextOut{}, err
		}
		return nil, taskContextNote(dir, note), nil
	})

	type branchChangesIn struct {
		Repo   string `json:"repo,omitempty" jsonschema:"repository the branch lives in: the directory you are working in or a repository from find_task (a path inside it also works). Omit when the project root is itself the repository"`
		Branch string `json:"branch,omitempty" jsonschema:"git branch; omit to use the branch checked out in the project root"`
	}
	type branchFile struct {
		File    string            `json:"file"`
		Symbols []query.SymbolHit `json:"symbols"`
	}
	type branchChangesOut struct {
		Branch    string       `json:"branch"`
		Base      string       `json:"base"`
		Files     []branchFile `json:"files"`
		Truncated bool         `json:"truncated"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "branch_changes",
		Description: "Files and symbols a git branch changed relative to the repository default branch (origin HEAD, else main, else master). " +
			"Use this when the branch has no handoff note, so a later chat does not have to rediscover the work. " +
			"branch defaults to the current checkout. Pass repo when find_task returned a nested repository.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in branchChangesIn) (*mcp.CallToolResult, branchChangesOut, error) {
		var out branchChangesOut
		dir, err := taskctx.Repo(root, in.Repo)
		if err != nil {
			return nil, out, err
		}
		branch := in.Branch
		if branch == "" {
			branch, err = taskctx.CurrentBranch(dir)
			if err != nil {
				return nil, out, err
			}
		}
		base, files, err := taskctx.ChangedFiles(dir, branch)
		if err != nil {
			return nil, out, err
		}
		out.Branch = branch
		out.Base = base
		const maxFiles = 40
		const perFile = 8
		if len(files) > maxFiles {
			files = files[:maxFiles]
			out.Truncated = true
		}
		out.Files = make([]branchFile, 0, len(files))
		for _, f := range files {
			entry := branchFile{File: f, Symbols: []query.SymbolHit{}}
			if q != nil {
				lookup := indexPath(root, dir, f)
				if hits, err := q.FileOutline(lookup); err == nil && len(hits) > 0 {
					if len(hits) > perFile {
						hits = hits[:perFile]
						out.Truncated = true
					}
					entry.Symbols = hits
				}
			}
			out.Files = append(out.Files, entry)
		}
		return nil, out, nil
	})

	type branchImpactIn struct {
		Repo     string `json:"repo,omitempty" jsonschema:"repository the branch lives in: the directory you are working in (a path inside it also works). Omit when the project root is itself the repository"`
		Branch   string `json:"branch,omitempty" jsonschema:"git branch; omit for the checked-out branch, whose uncommitted edits are then included"`
		Depth    int    `json:"depth,omitempty" jsonschema:"how many caller levels to walk, default 2, max 5"`
		PerLevel int    `json:"perLevel,omitempty" jsonschema:"max callers reported per level, default 25"`
	}
	type branchImpactOut struct {
		Branch        string              `json:"branch"`
		Base          string              `json:"base"`
		Changed       []query.SymbolHit   `json:"changed"`
		Levels        []query.ImpactLevel `json:"levels"`
		AffectedTests []string            `json:"affectedTests"`
		Unindexed     []string            `json:"unindexed,omitempty"`
		Truncated     bool                `json:"truncated"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "branch_impact",
		Description: "What a branch can break, in one call: the symbols its diff against the default branch touches (by changed lines, not whole files), " +
			"their callers outside the change grouped by distance, and the test files that reach them. " +
			"Use it to review a branch or merge request, or before pushing. branch defaults to the checked-out one and then includes uncommitted edits. " +
			"Lower bound: only exactly-resolved call edges are followed. unindexed lists changed files the index does not hold.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in branchImpactIn) (*mcp.CallToolResult, branchImpactOut, error) {
		out := branchImpactOut{Changed: []query.SymbolHit{}, Levels: []query.ImpactLevel{}, AffectedTests: []string{}}
		if q == nil {
			return nil, out, fmt.Errorf("branch_impact needs the index")
		}
		dir, err := taskctx.Repo(root, in.Repo)
		if err != nil {
			return nil, out, err
		}
		base, lines, err := taskctx.ChangedLines(dir, in.Branch)
		if err != nil {
			return nil, out, err
		}
		out.Base = base
		out.Branch = in.Branch
		if out.Branch == "" {
			out.Branch, _ = taskctx.CurrentBranch(dir)
		}
		files := make([]string, 0, len(lines))
		for f := range lines {
			files = append(files, f)
		}
		sort.Strings(files)
		const maxChanged = 80
		var seeds []string
		for _, f := range files {
			spans := make([]query.LineSpan, len(lines[f]))
			for i, r := range lines[f] {
				spans[i] = query.LineSpan{Start: r.Start, End: r.End}
			}
			hits, err := q.SymbolsTouched(indexPath(root, dir, f), spans)
			if err != nil {
				return nil, out, err
			}
			if len(hits) == 0 {
				if known, _ := q.FileOutline(indexPath(root, dir, f)); len(known) == 0 && len(out.Unindexed) < 20 {
					out.Unindexed = append(out.Unindexed, f)
				}
				continue
			}
			for _, h := range hits {
				seeds = append(seeds, h.FQN)
				if len(out.Changed) >= maxChanged {
					out.Truncated = true
					continue
				}
				h.Signature, h.Doc = "", ""
				out.Changed = append(out.Changed, h)
			}
		}
		if len(seeds) == 0 {
			return nil, out, nil
		}
		depth := in.Depth
		if depth <= 0 || depth > 5 {
			depth = 2
		}
		perLevel := in.PerLevel
		if perLevel <= 0 || perLevel > 200 {
			perLevel = 25
		}
		levels, tests, truncated, err := q.ImpactOf(seeds, depth, perLevel)
		if err != nil {
			return nil, out, err
		}
		if len(tests) == 0 {
			// Same fallback as impact: tests rarely hold exact call edges.
			if refs, err := q.TestFilesReferencing(seeds, 20); err == nil {
				tests = refs
			}
		}
		if levels != nil {
			out.Levels = levels
		}
		if tests != nil {
			out.AffectedTests = tests
		}
		out.Truncated = out.Truncated || truncated
		return nil, out, nil
	})

	type findTaskIn struct {
		ID string `json:"id" jsonschema:"task id as it appears in branch names, for example PAY-123"`
	}
	type findTaskHit struct {
		Repo    string `json:"repo,omitempty"`
		Branch  string `json:"branch"`
		HasNote bool   `json:"hasNote"`
		Preview string `json:"preview,omitempty"`
	}
	type findTaskOut struct {
		Results []findTaskHit `json:"results"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name: "find_task",
		Description: "Find git branches whose names match a task id, across the project and nested repositories. " +
			"Each repository may set task.branch in .kartograf.yml (a template containing {id}); otherwise the branch name only has to contain the id. " +
			"Returns the repository, branch, whether a handoff note exists, and its first line. " +
			"Use this when the user names a task instead of a branch, then get_task_context or branch_changes on the match.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in findTaskIn) (*mcp.CallToolResult, findTaskOut, error) {
		hits, err := taskctx.FindTask(root, in.ID)
		if err != nil {
			return nil, findTaskOut{}, err
		}
		out := make([]findTaskHit, 0, len(hits))
		for _, h := range hits {
			out = append(out, findTaskHit{Repo: h.Repo, Branch: h.Branch, HasNote: h.HasNote, Preview: h.Preview})
		}
		return nil, findTaskOut{Results: out}, nil
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "list_task_contexts",
		Description: "List branches that have a handoff note: name, updatedAt, and the first line. " +
			"Use this when follow-up work arrives and the current branch has no note.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in listTaskContextIn) (*mcp.CallToolResult, listTaskContextOut, error) {
		dir, err := taskctx.Repo(root, in.Repo)
		if err != nil {
			return nil, listTaskContextOut{}, err
		}
		list, err := taskctx.List(dir)
		if err != nil {
			return nil, listTaskContextOut{}, err
		}
		out := make([]taskContextSummary, 0, len(list))
		for _, s := range list {
			out = append(out, taskContextSummary{
				Branch:    s.Branch,
				UpdatedAt: formatUpdated(s.UpdatedAt),
				Preview:   s.Preview,
			})
		}
		return nil, listTaskContextOut{Results: out}, nil
	})
}

func taskContextNote(root string, note taskctx.Note) taskContextOut {
	return taskContextOut{
		Branch:     note.Branch,
		UpdatedAt:  formatUpdated(note.UpdatedAt),
		Body:       note.Body,
		StaleFiles: taskctx.StaleFiles(root, note),
	}
}

func formatUpdated(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// indexPath turns a path relative to a repository into the path the
// index knows it by, relative to the project root.
func indexPath(root, repoDir, file string) string {
	rel, err := filepath.Rel(root, repoDir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return file
	}
	return filepath.ToSlash(rel) + "/" + file
}
