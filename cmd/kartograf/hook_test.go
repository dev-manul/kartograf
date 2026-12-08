package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFormatStopOutput(t *testing.T) {
	if got := formatStopOutput(""); got != "" {
		t.Fatalf("empty = %q", got)
	}
	got := formatStopOutput("write the handoff")
	var payload map[string]string
	if err := json.Unmarshal([]byte(got), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["decision"] != "block" || !strings.Contains(payload["reason"], "handoff") {
		t.Fatalf("payload = %v", payload)
	}
}

func TestFormatHookOutput(t *testing.T) {
	if got := formatHookOutput(false, ""); got != "" {
		t.Fatalf("claude empty = %q", got)
	}
	if got := formatHookOutput(false, "note\n"); got != "note\n" {
		t.Fatalf("claude text = %q", got)
	}
	got := formatHookOutput(true, "")
	var payload map[string]any
	if err := json.Unmarshal([]byte(got), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["continue"] != true {
		t.Fatalf("payload = %v", payload)
	}
	if _, ok := payload["additional_context"]; ok {
		t.Fatal("empty cursor hook should omit additional_context")
	}
	got = formatHookOutput(true, "<kartograf_task>\n")
	if err := json.Unmarshal([]byte(got), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload["additional_context"].(string), "kartograf_task") {
		t.Fatalf("payload = %v", payload)
	}
}

func TestSearchPattern(t *testing.T) {
	for cmd, want := range map[string]string{
		`grep -rn "func LoadUser" internal/`:               "func LoadUser",
		`cd api && rg -n --type php 'class PayoutService'`: "class PayoutService",
		`git grep -n -e BillingTransaction -- src`:         "BillingTransaction",
		`grep -rn --include=*.go -A 3 parseRoute .`:        "parseRoute",
		`cat a.go | grep -c TODO_marker`:                   "TODO_marker",
		`/usr/bin/grep -E "foo_bar|baz" x`:                 "foo_bar|baz",
		`go test ./... && echo grep`:                       "",
		`ls -la`:                                           "",
		`grep -rn`:                                         "",
	} {
		if got := searchPattern(cmd); got != want {
			t.Errorf("searchPattern(%q) = %q, want %q", cmd, got, want)
		}
	}
}

func TestFormatToolOutput(t *testing.T) {
	if got := formatToolOutput("PostToolUse", ""); got != "" {
		t.Errorf("empty hint printed %q", got)
	}
	got := formatToolOutput("PostToolUse", "hint")
	want := `{"hookSpecificOutput":{"additionalContext":"hint","hookEventName":"PostToolUse"}}` + "\n"
	if got != want {
		t.Errorf("got %q", got)
	}
}
