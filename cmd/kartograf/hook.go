package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dev-manul/kartograf/internal/core/query"
	"github.com/dev-manul/kartograf/internal/core/store"
	"github.com/dev-manul/kartograf/internal/taskctx"
)

// hook is a prompt hook for Claude Code, Codex and Cursor. On the first
// prompt of a session it surfaces the handoff note for the current
// git branch, then looks up identifier-looking words from the prompt
// in the kartograf index and, on a match, adds a small block that
// nudges the agent to query the code graph instead of grepping.
//
// Claude Code reads plain text from stdout. Cursor's beforeSubmitPrompt
// hook reads a JSON object; pass --cursor or send a Cursor hook event
// and the same text goes out as additional_context.
//
// In Claude Code and Codex it also runs after a shell command or a
// built-in search: when the agent grepped for a name the index holds,
// it adds where that symbol is declared and which tool answers the
// rest, so the next lookup goes to the graph.
//
// Contract: output is injected into the conversation as context. It
// must be fast and silent when it has nothing to say, and must always
// exit 0 — a hook failure must never block the user's prompt.
func newHookCmd() *cobra.Command {
	var root string
	var cursor bool
	cmd := &cobra.Command{
		Use:    "hook",
		Short:  "Prompt hook: surface the branch handoff and indexed symbols mentioned in the prompt",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			runHook(root, cursor) // best-effort by design
			return nil
		},
	}
	cmd.Flags().StringVar(&root, "root", ".", "project root whose index to query")
	cmd.Flags().BoolVar(&cursor, "cursor", false, "emit Cursor hook JSON (additional_context) instead of plain text")
	return cmd
}

type hookInput struct {
	Prompt         string `json:"prompt"`
	SessionID      string `json:"session_id"`
	ConversationID string `json:"conversation_id"`
	HookEvent      string `json:"hook_event_name"`
	StopHookActive bool   `json:"stop_hook_active"`
	ToolName       string `json:"tool_name"`
	ToolInput      struct {
		Command string `json:"command"` // Bash
		Pattern string `json:"pattern"` // Claude Code's Grep tool
	} `json:"tool_input"`
}

func runHook(root string, cursor bool) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return
	}
	var in hookInput
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err == nil {
		_ = json.Unmarshal(raw, &in)
	}
	if in.HookEvent == "beforeSubmitPrompt" || in.HookEvent == "sessionStart" {
		cursor = true
	}
	session := in.SessionID
	if session == "" {
		session = in.ConversationID
	}
	// Stop runs when the turn is about to end. A block decision asks
	// the agent for one more turn, so it only fires when the handoff
	// is missing or stale, and only once per session and branch.
	if in.HookEvent == "Stop" {
		if !in.StopHookActive {
			fmt.Print(formatStopOutput(taskctx.HandoffNudge(absRoot, session, in.StopHookActive)))
		}
		return
	}
	// A tool event: the agent searched text for something the index
	// may hold. The hint rides along with the search result.
	if in.HookEvent == "PreToolUse" || in.HookEvent == "PostToolUse" {
		fmt.Print(formatToolOutput(in.HookEvent, searchHint(absRoot, in)))
		return
	}
	var body strings.Builder
	defer func() {
		fmt.Print(formatHookOutput(cursor, body.String()))
	}()

	if text := taskctx.HookText(absRoot, session); text != "" {
		body.WriteString(text)
	}
	if in.Prompt == "" {
		return
	}

	dbPath, err := store.DefaultPath(absRoot)
	if err != nil {
		return
	}
	if _, err := os.Stat(dbPath); err != nil {
		return // no index yet — never create one from a hook
	}

	names := identifierCandidates(in.Prompt)
	if len(names) == 0 {
		return
	}

	s, err := store.Open(dbPath, absRoot)
	if err != nil {
		return
	}
	defer s.Close()
	hits, err := query.New(s, absRoot).SymbolsByNames(names, 5)
	if err != nil || len(hits) == 0 {
		return
	}

	fmt.Fprintf(&body, "<kartograf_context note=%q>\n", "the kartograf index has symbols matching this prompt — query the code graph before grepping files.")
	body.WriteString("Matching indexed symbols:\n")
	for _, h := range hits {
		fmt.Fprintf(&body, "  - %s (%s — %s:%d)\n", h.FQN, h.Kind, h.File, h.Line)
	}
	body.WriteString("Call the kartograf `explore` tool once with the relevant name for source, callers and hierarchy; use get_callers/find_references for specific slices.\n")
	body.WriteString("</kartograf_context>\n")
}

// searchHint answers a text search for a symbol name from the index:
// where the symbol is declared and which tool gives the rest. Empty
// when the tool call is not a search, names nothing the index knows,
// or there is no index.
func searchHint(absRoot string, in hookInput) string {
	pattern := in.ToolInput.Pattern
	if in.ToolName != "Grep" {
		pattern = searchPattern(in.ToolInput.Command)
	}
	names := identifierCandidates(pattern)
	if len(names) == 0 {
		return ""
	}
	dbPath, err := store.DefaultPath(absRoot)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(dbPath); err != nil {
		return ""
	}
	s, err := store.Open(dbPath, absRoot)
	if err != nil {
		return ""
	}
	defer s.Close()
	hits, err := query.New(s, absRoot).SymbolsByNames(names, 4)
	if err != nil || len(hits) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("kartograf has this in its index, no text search needed:\n")
	for _, h := range hits {
		fmt.Fprintf(&b, "  - %s (%s) is declared at %s:%d\n", h.FQN, h.Kind, h.File, h.Line)
	}
	b.WriteString("For who calls it use get_callers, for every use find_references, for source with callers explore.\n")
	return b.String()
}

// searchTools are the commands whose first plain argument is a
// pattern to look for.
var searchTools = map[string]bool{"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "ack": true}

// valueFlags are search flags followed by a value that is not the
// pattern.
var valueFlags = map[string]bool{
	"-A": true, "-B": true, "-C": true, "-m": true, "-f": true, "-g": true, "-t": true, "-T": true,
	"--include": true, "--exclude": true, "--exclude-dir": true, "--glob": true, "--type": true,
	"--max-count": true, "--context": true, "--after-context": true, "--before-context": true,
}

// searchPattern returns the pattern of the first grep-like command in
// a shell line (`cd x && grep -rn "func Foo" .`, `git grep Foo`), or
// "" when the line runs none. `-e pattern` is honoured; a pattern
// built by the shell ($VAR, backticks) is returned as written and
// simply yields no identifier.
func searchPattern(command string) string {
	words := shellWords(command)
	for i := 0; i < len(words); i++ {
		name := words[i]
		if slash := strings.LastIndexByte(name, '/'); slash >= 0 {
			name = name[slash+1:]
		}
		if !searchTools[name] {
			continue
		}
		for j := i + 1; j < len(words); j++ {
			w := words[j]
			switch {
			case w == "|" || w == "&&" || w == ";" || w == "||":
				j = len(words)
			case w == "-e" || w == "--regexp":
				if j+1 < len(words) {
					return words[j+1]
				}
			case valueFlags[w]:
				j++
			case strings.HasPrefix(w, "-"):
			default:
				return w
			}
		}
	}
	return ""
}

// shellWords splits a command line on blanks, keeping quoted text
// together and control operators apart. It is not a shell parser: it
// only has to find a search command and its pattern.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	quote := byte(0)
	has := false
	flush := func() {
		if has {
			words = append(words, cur.String())
			cur.Reset()
			has = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				if c == '\\' && quote == '"' && i+1 < len(s) {
					i++
					c = s[i]
				}
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
			has = true
		case c == ' ' || c == '\t' || c == '\n':
			flush()
		case c == '|' || c == ';' || c == '&':
			flush()
			op := string(c)
			if i+1 < len(s) && s[i+1] == c {
				op += string(c)
				i++
			}
			words = append(words, op)
		default:
			cur.WriteByte(c)
			has = true
		}
	}
	flush()
	return words
}

// formatToolOutput is the JSON Claude Code and Codex read from a tool
// hook: context added next to the tool result, with no say on whether
// the call runs. Plain text is ignored for these events.
func formatToolOutput(event, text string) string {
	if text == "" {
		return ""
	}
	data, err := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]string{
			"hookEventName":     event,
			"additionalContext": text,
		},
	})
	if err != nil {
		return ""
	}
	return string(data) + "\n"
}

// formatHookOutput wraps text for the client that invoked the hook.
// Cursor wants JSON; Claude Code wants the text itself. Empty Claude
// output stays empty so a quiet hook adds nothing.
// formatStopOutput is the JSON both Claude Code and Codex read from a
// Stop hook. An empty reason allows the turn to end.
func formatStopOutput(reason string) string {
	if reason == "" {
		return ""
	}
	data, err := json.Marshal(map[string]string{
		"decision": "block",
		"reason":   reason,
	})
	if err != nil {
		return ""
	}
	return string(data) + "\n"
}

func formatHookOutput(cursor bool, text string) string {
	if !cursor {
		return text
	}
	payload := map[string]any{"continue": true}
	if text != "" {
		payload["additional_context"] = text
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "{\"continue\":true}\n"
	}
	return string(data) + "\n"
}

var identRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]{2,}`)

// identifierCandidates extracts words that plausibly name code symbols:
// CamelCase, snake_case, or the tail of qualified names (Foo::bar,
// api.Client, mod#Button). Plain lowercase prose words are skipped.
func identifierCandidates(prompt string) []string {
	seen := map[string]bool{}
	var out []string
	for _, tok := range identRe.FindAllString(prompt, 60) {
		hasUpper := strings.ToLower(tok) != tok
		interior := strings.ContainsAny(tok[1:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") || strings.Contains(tok, "_")
		if !hasUpper && !interior {
			continue
		}
		if len(tok) < 3 || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}
