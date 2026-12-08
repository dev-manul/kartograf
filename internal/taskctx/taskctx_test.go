package taskctx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func initRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "kartograf@example.com")
	runGit(t, root, "config", "user.name", "kartograf")
	runGit(t, root, "commit", "--allow-empty", "-m", "init")
	return root
}

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestBranchSwitchKeepsBothNotes(t *testing.T) {
	root := initRepo(t)
	runGit(t, root, "checkout", "-b", "feature/pay")
	if _, err := Put(root, "", "pay work\nnext: wire the handler"); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "checkout", "-b", "feature/other")
	if _, err := Put(root, "", "other work"); err != nil {
		t.Fatal(err)
	}

	runGit(t, root, "checkout", "feature/pay")
	note, err := Get(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if note.Branch != "feature/pay" || note.Body != "pay work\nnext: wire the handler" {
		t.Fatalf("note = %+v", note)
	}
	if note.UpdatedAt.IsZero() {
		t.Fatal("missing updated time")
	}

	status := runGit(t, root, "status", "--porcelain")
	if status != "" {
		t.Fatalf("working tree dirty:\n%s", status)
	}
	common := runGit(t, root, "rev-parse", "--git-common-dir")
	if !filepath.IsAbs(common) {
		common = filepath.Join(root, common)
	}
	if _, err := os.Stat(filepath.Join(common, "kartograf", "context", "feature--pay.md")); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeSharesNote(t *testing.T) {
	root := initRepo(t)
	runGit(t, root, "checkout", "-b", "feature/pay")
	if _, err := Put(root, "", "shared"); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "checkout", "main")
	wt := filepath.Join(t.TempDir(), "wt")
	runGit(t, root, "worktree", "add", wt, "feature/pay")

	note, err := Get(wt, "")
	if err != nil {
		t.Fatal(err)
	}
	if note.Branch != "feature/pay" || note.Body != "shared" {
		t.Fatalf("note = %+v", note)
	}
}

func TestDetachedHEAD(t *testing.T) {
	root := initRepo(t)
	sha := runGit(t, root, "rev-parse", "--short=12", "HEAD")
	runGit(t, root, "checkout", "--detach")

	branch, err := CurrentBranch(root)
	if err != nil {
		t.Fatal(err)
	}
	if branch != "HEAD@"+sha {
		t.Fatalf("branch = %q", branch)
	}
	if _, err := Put(root, "", "detached note"); err != nil {
		t.Fatal(err)
	}
	note, err := Get(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if note.Branch != branch || note.Body != "detached note" {
		t.Fatalf("note = %+v", note)
	}
}

func TestMissingNoteAndDelete(t *testing.T) {
	root := initRepo(t)
	note, err := Get(root, "feature/missing")
	if err != nil {
		t.Fatal(err)
	}
	if note.Branch != "feature/missing" || note.Body != "" || !note.UpdatedAt.IsZero() {
		t.Fatalf("note = %+v", note)
	}

	if _, err := Put(root, "feature/missing", "temp"); err != nil {
		t.Fatal(err)
	}
	if _, err := Put(root, "feature/missing", "  \n"); err != nil {
		t.Fatal(err)
	}
	note, err = Get(root, "feature/missing")
	if err != nil || note.Body != "" {
		t.Fatalf("after delete: %+v %v", note, err)
	}
	list, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("list = %+v", list)
	}
}

func TestNameCollision(t *testing.T) {
	root := initRepo(t)
	if _, err := Put(root, "feature/pay", "slash"); err != nil {
		t.Fatal(err)
	}
	if _, err := Put(root, "feature--pay", "flat"); err == nil {
		t.Fatal("expected collision")
	}
	note, err := Get(root, "feature/pay")
	if err != nil || note.Body != "slash" {
		t.Fatalf("note = %+v %v", note, err)
	}
	if _, err := Put(root, "feature--pay", ""); err == nil {
		t.Fatal("empty body must not delete the other branch's note")
	}
}

func TestBodyLimit(t *testing.T) {
	root := initRepo(t)
	if _, err := Put(root, "main", strings.Repeat("a", MaxBody)); err != nil {
		t.Fatal(err)
	}
	if _, err := Put(root, "main", strings.Repeat("a", MaxBody+1)); err == nil {
		t.Fatal("expected size error")
	}
}

func TestInvalidBranch(t *testing.T) {
	root := initRepo(t)
	for _, name := range []string{"../x", "feature/../../main", "a\nb"} {
		if _, err := Put(root, name, "nope"); err == nil {
			t.Fatalf("branch %q accepted", name)
		}
	}
}

func TestNotAGitRepo(t *testing.T) {
	dir := t.TempDir()
	if _, err := CurrentBranch(dir); err == nil {
		t.Fatal("expected error")
	}
	if _, err := List(dir); err == nil {
		t.Fatal("expected error")
	}
	if HookText(dir, "sess") != "" {
		t.Fatal("hook text on a non-repo")
	}
}

func TestListOrdersByUpdatedAt(t *testing.T) {
	root := initRepo(t)
	orig := now
	t.Cleanup(func() { now = orig })

	now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	if _, err := Put(root, "old", "older work"); err != nil {
		t.Fatal(err)
	}
	now = func() time.Time { return time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC) }
	if _, err := Put(root, "new", "newer work\nmore"); err != nil {
		t.Fatal(err)
	}

	list, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Branch != "new" || list[1].Branch != "old" {
		t.Fatalf("list = %+v", list)
	}
	if list[0].Preview != "newer work" {
		t.Fatalf("preview = %q", list[0].Preview)
	}
}

func TestHookTextOncePerSession(t *testing.T) {
	root := initRepo(t)
	if HookText(root, "") != "" {
		t.Fatal("empty session id must stay quiet")
	}
	if HookText(root, "sess-a") != "" {
		t.Fatal("expected silence with no note")
	}
	if _, err := Put(root, "", "goal: pay\nstatus: halfway\nnext: handler\n"); err != nil {
		t.Fatal(err)
	}
	// sess-a already ran, so the note the agent writes stays in the
	// tool result and is not injected again.
	if HookText(root, "sess-a") != "" {
		t.Fatal("session was injected twice")
	}
	text := HookText(root, "sess-b")
	if !strings.Contains(text, "goal: pay") || !strings.Contains(text, "</kartograf_task>") {
		t.Fatalf("hook text:\n%s", text)
	}
	if HookText(root, "sess-b") != "" {
		t.Fatal("same session injected twice")
	}
}

func TestHookTextRepeatsOnBranchSwitch(t *testing.T) {
	root := initRepo(t)
	if _, err := Put(root, "main", "goal: main work\n"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(HookText(root, "sess"), "goal: main work") {
		t.Fatal("missing main note")
	}
	if HookText(root, "sess") != "" {
		t.Fatal("repeated on the same branch")
	}
	runGit(t, root, "checkout", "-b", "feature/pay")
	if _, err := Put(root, "feature/pay", "goal: pay work\n"); err != nil {
		t.Fatal(err)
	}
	text := HookText(root, "sess")
	if !strings.Contains(text, `branch="feature/pay"`) || !strings.Contains(text, "goal: pay work") {
		t.Fatalf("after switch:\n%s", text)
	}
	if HookText(root, "sess") != "" {
		t.Fatal("repeated on the new branch")
	}
}

func TestStaleFiles(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "src.go", "package p\n")
	runGit(t, root, "add", "src.go")
	commitAt(t, root, "add src", "2026-01-01T00:00:00Z")

	orig := now
	t.Cleanup(func() { now = orig })
	now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	note, err := Put(root, "main", "done: src.go\n")
	if err != nil {
		t.Fatal(err)
	}
	if stale := StaleFiles(root, note); len(stale) != 0 {
		t.Fatalf("stale before edit = %v", stale)
	}

	writeFile(t, root, "src.go", "package p\nfunc F() {}\n")
	runGit(t, root, "add", "src.go")
	commitAt(t, root, "edit src", "2026-01-03T00:00:00Z")
	note, err = Get(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	stale := StaleFiles(root, note)
	if len(stale) != 1 || stale[0] != "src.go" {
		t.Fatalf("stale = %v", stale)
	}
}

func commitAt(t *testing.T, root, msg, when string) {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "commit", "-m", msg)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+when, "GIT_COMMITTER_DATE="+when)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
}

func TestChangedFiles(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "a.go", "package a\n")
	runGit(t, root, "add", "a.go")
	runGit(t, root, "commit", "-m", "add a")
	runGit(t, root, "checkout", "-b", "feature/pay")
	writeFile(t, root, "b.go", "package b\n")
	runGit(t, root, "add", "b.go")
	runGit(t, root, "commit", "-m", "add b")

	base, files, err := ChangedFiles(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if base != "main" {
		t.Fatalf("base = %q", base)
	}
	if len(files) != 1 || files[0] != "b.go" {
		t.Fatalf("files = %v", files)
	}
}

func TestChangedLines(t *testing.T) {
	root := initRepo(t)
	writeFile(t, root, "a.go", "package a\n\nfunc A() {\n\treturn\n}\n\nfunc B() {\n\treturn\n}\n")
	writeFile(t, root, "gone.go", "package a\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "add a")
	runGit(t, root, "checkout", "-b", "feature/pay")
	// Line 4 replaced by two lines (committed), line 8 of the old file
	// deleted (left uncommitted), one file removed.
	writeFile(t, root, "a.go", "package a\n\nfunc A() {\n\tx := 1\n\t_ = x\n}\n\nfunc B() {\n\treturn\n}\n")
	runGit(t, root, "rm", "-q", "gone.go")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "change A")
	writeFile(t, root, "a.go", "package a\n\nfunc A() {\n\tx := 1\n\t_ = x\n}\n\nfunc B() {\n}\n")

	base, lines, err := ChangedLines(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if base != "main" || len(lines) != 1 {
		t.Fatalf("base = %q, lines = %v", base, lines)
	}
	got := lines["a.go"]
	if len(got) != 2 || got[0] != (LineRange{4, 5}) || got[1] != (LineRange{8, 9}) {
		t.Fatalf("a.go = %v", got)
	}

	// Another branch is read from its commits only.
	runGit(t, root, "stash", "-q")
	runGit(t, root, "checkout", "-q", "main")
	_, lines, err = ChangedLines(root, "feature/pay")
	if err != nil {
		t.Fatal(err)
	}
	if got := lines["a.go"]; len(got) != 1 || got[0] != (LineRange{4, 5}) {
		t.Fatalf("from main: a.go = %v", got)
	}
}

func TestHandoffNudge(t *testing.T) {
	root := initRepo(t)
	if HandoffNudge(root, "sess", false) != "" {
		t.Fatal("clean checkout should stay quiet")
	}
	writeFile(t, root, "src.go", "package p\n")
	if !strings.Contains(HandoffNudge(root, "sess", false), "put_task_context") {
		t.Fatal("dirty tree with no note should nudge")
	}
	if HandoffNudge(root, "sess", false) != "" {
		t.Fatal("second nudge in the same session")
	}
	if HandoffNudge(root, "fresh", true) != "" {
		t.Fatal("stop_hook_active must not nudge")
	}

	other := initRepo(t)
	orig := now
	t.Cleanup(func() { now = orig })
	now = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	if _, err := Put(other, "main", "goal: done\n"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, other, "src.go", "package p\n")
	runGit(t, other, "add", "src.go")
	commitAt(t, other, "add src", "2026-01-03T00:00:00Z")
	if !strings.Contains(HandoffNudge(other, "sess-2", false), "put_task_context") {
		t.Fatal("commit after the note should nudge")
	}
}

func TestFindTask(t *testing.T) {
	root := t.TempDir()
	pay := filepath.Join(root, "payments")
	auth := filepath.Join(root, "auth")
	initAt(t, pay)
	initAt(t, auth)
	runGit(t, pay, "checkout", "-b", "feature/PAY-123-report")
	if err := os.WriteFile(filepath.Join(pay, ".kartograf.yml"), []byte("task:\n  branch: \"feature/{id}\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Put(pay, "feature/PAY-123-report", "goal: fix the report\n"); err != nil {
		t.Fatal(err)
	}
	runGit(t, auth, "checkout", "-b", "bugfix/PAY-999")

	hits, err := FindTask(root, "PAY-123")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Repo != "payments" || hits[0].Branch != "feature/PAY-123-report" || !hits[0].HasNote {
		t.Fatalf("hits = %+v", hits)
	}
	if hits[0].Preview != "goal: fix the report" {
		t.Fatalf("preview = %q", hits[0].Preview)
	}
	hits, err = FindTask(root, "pay-999")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Repo != "auth" || hits[0].HasNote {
		t.Fatalf("hits = %+v", hits)
	}
	if _, err := FindTask(root, "  "); err == nil {
		t.Fatal("empty id")
	}
	got, err := Repo(root, "payments")
	if err != nil || got != pay {
		t.Fatalf("Repo = %q %v", got, err)
	}
	if _, err := Repo(root, "../secrets"); err == nil {
		t.Fatal("escape")
	}
	// The agent names what it knows: its working directory, absolute or
	// below the repository root.
	sub := filepath.Join(pay, "src", "report")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"payments/src/report", sub, pay} {
		if got, err := Repo(root, rel); err != nil || got != pay {
			t.Fatalf("Repo(%q) = %q %v", rel, got, err)
		}
	}
	if _, err := Repo(root, filepath.Dir(root)); err == nil {
		t.Fatal("absolute path outside the project")
	}
	if _, err := Repo(root, "docs"); err == nil {
		t.Fatal("a directory outside every repository")
	}
	// A workspace root is not a checkout: the error lists where to go.
	_, err = Repo(root, "")
	if err == nil || !strings.Contains(err.Error(), "auth, payments") {
		t.Fatalf("workspace root without repo: %v", err)
	}
	// With a single repository below the root there is nothing to ask.
	solo := t.TempDir()
	only := filepath.Join(solo, "service")
	initAt(t, only)
	if got, err := Repo(solo, ""); err != nil || got != only {
		t.Fatalf("single nested repo = %q %v", got, err)
	}
	hits, err = FindTask(root, "NOPE")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("hits = %+v", hits)
	}
}

func initAt(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "kartograf@example.com")
	runGit(t, root, "config", "user.name", "kartograf")
	runGit(t, root, "commit", "--allow-empty", "-m", "init")
}

func TestHookTextListsOtherBranches(t *testing.T) {
	root := initRepo(t)
	if _, err := Put(root, "feature/old", "goal: payments\nstatus: shipped the handler\n"); err != nil {
		t.Fatal(err)
	}
	text := HookText(root, "sess")
	if !strings.Contains(text, "feature/old") || !strings.Contains(text, "payments") || !strings.Contains(text, "kartograf_tasks") {
		t.Fatalf("hook text:\n%s", text)
	}
	if strings.Contains(text, "kartograf_task ") {
		t.Fatal("current branch has no note and should not get a task block")
	}
}
