package main

import (
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

func TestNotifyHookReportsTheEvent(t *testing.T) {
	cases := map[string]struct {
		args  []string
		stdin string
		want  map[string]any
	}{
		"input": {[]string{"input"}, `{"tool_name":"Bash"}`, map[string]any{"event": "input"}},
		"error": {[]string{"error"}, "", map[string]any{"event": "error"}},
		"quiet done": {
			[]string{"done"},
			`{"background_tasks":[]}`,
			map[string]any{"event": "done", "subagents": 0.0, "commands": 0.0},
		},
		"done with work left": {
			[]string{"done"},
			`{"background_tasks":[{"type":"subagent","status":"running"},{"type":"shell","status":"running"},` +
				`{"type":"monitor","status":"running"},{"type":"shell","status":"completed"}]}`,
			map[string]any{"event": "done", "subagents": 1.0, "commands": 2.0},
		},
		// qwen-code lists its subagents only and gives them no type.
		"done with qwen-code subagents left": {
			[]string{"done"},
			`{"background_tasks":[{"agent_type":"Explore","status":"running"},{"agent_type":"unknown","status":"paused"}]}`,
			map[string]any{"event": "done", "subagents": 1.0, "commands": 0.0},
		},
		"done with grok-build work left": {
			[]string{"done"},
			`{"reason":"end_turn","backgroundTasks":[{"type":"subagent","status":"running","agentType":"explore"},` +
				`{"type":"shell","status":"running"}]}`,
			map[string]any{"event": "done", "subagents": 1.0, "commands": 1.0},
		},
		"kimi-code main agent done": {
			[]string{"done"},
			`{"hook_event_name":"Stop","agent_id":"main"}`,
			map[string]any{"event": "done", "subagents": 0.0, "commands": 0.0},
		},
		"kimi-code main agent question": {
			[]string{"input"},
			`{"hook_event_name":"PreToolUse","agent_id":"main"}`,
			map[string]any{"event": "input"},
		},
		"unreadable input": {
			[]string{"done"},
			"not json",
			map[string]any{"event": "done", "subagents": 0.0, "commands": 0.0},
		},
		// A subagent's question tool answers with an error instead of asking.
		"subagent approval": {
			[]string{"input"},
			`{"hook_event_name":"PermissionRequest","agent_id":"a1"}`,
			map[string]any{"event": "input"},
		},
		"root question": {
			[]string{"input"},
			`{"hook_event_name":"PreToolUse","tool_name":"request_user_input"}`,
			map[string]any{"event": "input"},
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			spool := t.TempDir()
			t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", spool)
			var stdout strings.Builder

			code := runProgram(
				"agents-sandbox-guest", append([]string{"notify-hook"}, testCase.args...),
				strings.NewReader(testCase.stdin), &stdout, io.Discard,
			)

			got := spooledRequests(t, spool)
			if code != 0 || stdout.Len() != 0 || len(got) != 1 || !reflect.DeepEqual(got[0], testCase.want) {
				t.Errorf("code %d, stdout %q, requests %v, want %v", code, stdout.String(), got, testCase.want)
			}
		})
	}
}

func TestNotifyHookWithoutAnEventReportsNothing(t *testing.T) {
	spool := t.TempDir()
	t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", spool)

	code := runProgram("agents-sandbox-guest", []string{"notify-hook"}, nil, io.Discard, io.Discard)

	if got := spooledRequests(t, spool); code != 0 || len(got) != 0 {
		t.Errorf("code %d, requests %v", code, got)
	}
}

func TestNotifyHookStaysSilentWhereTheUserSeesNothing(t *testing.T) {
	codexHome := t.TempDir()
	cases := map[string]struct {
		event, stdin, codexHome string
	}{
		"subagent question": {
			event: "input", stdin: `{"hook_event_name":"PreToolUse","agent_id":"a1"}`,
		},
		"grok-build subagent question": {
			event: "input", stdin: `{"hook_event_name":"PreToolUse","subagentType":"explore"}`,
		},
		"failed subagent": {
			event: "error", stdin: `{"hook_event_name":"StopFailure","subagentType":"explore"}`,
		},
		"finished subagent": {
			event: "done", stdin: `{"hook_event_name":"Stop","agent_id":"a1"}`,
		},
		// grok-build runs its Stop hooks once more when a session ends.
		"session end": {
			event: "done", stdin: `{"hook_event_name":"Stop","reason":"channel_closed"}`,
		},
		"memory consolidation": {
			event: "done", codexHome: codexHome,
			stdin: `{"cwd":"` + codexHome + `/memories"}`,
		},
		"memory consolidation in the default home": {
			event: "done", stdin: `{"cwd":"/home/dev/.codex/memories_v2"}`,
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			spool := t.TempDir()
			t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", spool)
			t.Setenv("HOME", "/home/dev")
			t.Setenv("CODEX_HOME", testCase.codexHome)

			code := runProgram(
				"agents-sandbox-guest", []string{"notify-hook", testCase.event},
				strings.NewReader(testCase.stdin), io.Discard, io.Discard,
			)

			if got := spooledRequests(t, spool); code != 0 || len(got) != 0 {
				t.Errorf("code %d, requests %v", code, got)
			}
		})
	}
}

func TestNotifyHookReportsATurnOutsideTheMemoryDirectories(t *testing.T) {
	for _, cwd := range []string{"/workspace", "/workspace/memories", "/home/dev/.codex", ""} {
		spool := t.TempDir()
		t.Setenv("AGENTS_SANDBOX_NOTIFY_SPOOL", spool)
		t.Setenv("HOME", "/home/dev")
		t.Setenv("CODEX_HOME", "")

		runProgram(
			"agents-sandbox-guest", []string{"notify-hook", "done"},
			strings.NewReader(`{"cwd":"`+cwd+`"}`), io.Discard, io.Discard,
		)

		if got := spooledRequests(t, spool); len(got) != 1 {
			t.Errorf("cwd %q: requests %v", cwd, got)
		}
	}
}

func TestHookEventsMatchGuestContract(t *testing.T) {
	if eventDone != guest.EventDone || eventInput != guest.EventInput {
		t.Fatalf(
			"helper events (%q, %q) do not match guest contract (%q, %q)",
			eventDone, eventInput, guest.EventDone, guest.EventInput,
		)
	}
}
