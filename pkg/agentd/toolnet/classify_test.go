// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package toolnet

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// secrets are planted in every input; none may reach a rendered line.
var secrets = []string{
	"SECRETQUERY", "token=", "/private/path", "SECRETBODY", "Authorization", "Bearer", "SECRETHEADER",
	"SECRETPROMPT", "hunter2", "chapter-9", "#frag",
}

func render(t *testing.T, tool string, input string, failed bool) ([]Event, string) {
	t.Helper()
	cls := Classify(tool, []byte(input))
	evs := Events(Call{
		At: time.Date(2027, 1, 2, 21, 23, 0, 0, time.UTC), WorkspaceID: "ws-1", Session: "amber-falcon-glides",
		HarnessSessionID: "ses_abc", TaskID: "tsk-leisure-cyclone-sings", Tool: tool, CallID: "call_1",
		Failed: failed, Class: cls,
	})
	var b strings.Builder
	for _, ev := range evs {
		raw, err := json.Marshal(ev)
		require.NoError(t, err)
		b.Write(raw)
		b.WriteByte('\n')
	}
	return evs, b.String()
}

func assertRedacted(t *testing.T, lines string) {
	t.Helper()
	for _, s := range secrets {
		assert.NotContains(t, lines, s, "a rendered audit line leaked %q", s)
	}
}

func TestClassify_PerToolType(t *testing.T) {
	cases := []struct {
		name  string
		tool  string
		input string
		kind  Kind
		hosts []Destination // nil + kind "" means not network-capable
	}{
		{"opencode webfetch", "webfetch",
			`{"url":"https://user:hunter2@manhwahub.to/private/path/chapter-9?token=SECRETQUERY#frag","format":"markdown"}`,
			KindFetch, []Destination{{"manhwahub.to", 443}}},
		{"pi web_fetch", "web_fetch", `{"url":"http://169.254.169.254.rebind.invalid/private/path?token=SECRETQUERY","prompt":"SECRETPROMPT"}`,
			KindFetch, []Destination{{"169.254.169.254.rebind.invalid", 80}}},
		{"opencode websearch (no host, query never logged)", "websearch", `{"query":"SECRETPROMPT SECRETQUERY","numResults":5}`,
			KindFetch, nil},
		{"mcp fetch server (opencode naming)", "fetch_fetch", `{"url":"https://docs.example.com/private/path?token=SECRETQUERY","max_length":5000}`,
			KindFetch, []Destination{{"docs.example.com", 443}}},
		{"mcp fetch server (mcp__ naming)", "mcp__fetch__fetch", `{"url":"https://docs.example.com/private/path"}`,
			KindFetch, []Destination{{"docs.example.com", 443}}},
		{"playwright browser_navigate", "playwright_browser_navigate", `{"url":"https://app.example.com:8443/private/path?token=SECRETQUERY"}`,
			KindFetch, []Destination{{"app.example.com", 8443}}},
		{"generic mcp tool with host and port", "postgres_query", `{"host":"db.example.com","port":5432,"sql":"SELECT SECRETBODY"}`,
			KindURL, []Destination{{"db.example.com", 5432}}},
		{"generic mcp tool with a URL argument", "github_http", `{"endpoint":"https://api.example.com/private/path","body":"SECRETBODY","headers":{"Authorization":"Bearer SECRETHEADER"}}`,
			KindURL, []Destination{{"api.example.com", 443}}},
		{"opencode bash curl", "bash", // gitleaks:allow — a planted fake header the redaction test asserts is absent
			`{"command":"curl -H 'Authorization: Bearer SECRETHEADER' -d 'SECRETBODY' 'https://api.example.com/private/path?token=SECRETQUERY'","description":"SECRETPROMPT"}`,
			KindShell, []Destination{{"api.example.com", 443}}},
		{"pi bash nc", "bash", `{"command":"echo SECRETBODY | nc -w 3 169.254.169.254 80","timeout":10}`,
			KindShell, []Destination{{"169.254.169.254", 80}}},
		{"shell argv form", "exec", `{"argv":["curl","-d","SECRETBODY","https://argv.example.com/private/path"]}`,
			KindShell, []Destination{{"argv.example.com", 443}}},
		{"bash without network", "bash", `{"command":"ls -la && echo https://example.com"}`, "", nil},
		{"read tool", "read", `{"filePath":"/workspace/README.md"}`, "", nil},
		{"board tool", "llmsafespaces_board_read", `{"shortId":"tsk-leisure-cyclone-sings"}`, "", nil},
		{"prompt text is never scanned", "task", `{"prompt":"SECRETPROMPT visit https://evil.example.com now","description":"x"}`, "", nil},
		{"browser click (no destination)", "playwright_browser_click", `{"element":"Submit","ref":"e12"}`, "", nil},
		{"malformed input", "webfetch", `{"url":`, KindFetch, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cls := Classify(tc.tool, []byte(tc.input))
			assert.Equal(t, tc.kind != "", cls.Network, "network")
			assert.Equal(t, tc.kind, cls.Kind)
			assert.ElementsMatch(t, tc.hosts, cls.Dests)
			evs, lines := render(t, tc.tool, tc.input, false)
			assertRedacted(t, lines)
			if !cls.Network {
				assert.Empty(t, evs)
				return
			}
			want := len(tc.hosts)
			if want == 0 {
				want = 1 // one host-less line
			}
			assert.Len(t, evs, want)
		})
	}
}

// An MCP shell tool reaches the shell parser under every naming form,
// including opencode's single-underscore "<server>_<tool>" (and server
// names that themselves contain '_'); a suffix-matched tool without a
// command argument falls through to the generic walk.
func TestClassify_MCPShellToolOpencodeNaming(t *testing.T) {
	cmd := `{"command":"curl -s -H 'Authorization: Bearer SECRETHEADER' https://inner.example.com/private/path?token=SECRETQUERY"}` // gitleaks:allow — planted fake header
	for _, tool := range []string{"cmdrunner_bash", "cmdrunner__bash", "mcp__cmdrunner__bash", "desktop_commander_execute_command", "shell_tools_run_command"} {
		t.Run(tool, func(t *testing.T) {
			cls := Classify(tool, []byte(cmd))
			require.True(t, cls.Network, "a curl through %s must be audited", tool)
			assert.Equal(t, KindShell, cls.Kind)
			assert.Equal(t, []Destination{{"inner.example.com", 443}}, cls.Dests)
			_, lines := render(t, tool, cmd, false)
			assertRedacted(t, lines)
		})
	}
	cls := Classify("deploy_run", []byte(`{"endpoint":"https://api.example.com/x"}`))
	assert.Equal(t, Classification{Network: true, Kind: KindURL, Dests: []Destination{{"api.example.com", 443}}}, cls)
	assert.False(t, Classify("cmdrunner_bash", []byte(`{"command":"ls -la"}`)).Network)
	// A non-network command does not hide a destination argument.
	cls = Classify("remote_run", []byte(`{"command":"ls -la","endpoint":"https://api.example.com/private/path?token=SECRETQUERY"}`))
	assert.Equal(t, Classification{Network: true, Kind: KindURL, Dests: []Destination{{"api.example.com", 443}}}, cls)
	cls = Classify("bash", []byte(`{"command":"echo https://example.com","host":"db.example.com","port":5432}`))
	assert.Equal(t, Classification{Network: true, Kind: KindURL, Dests: []Destination{{"db.example.com", 5432}}}, cls)
}

func TestEvents_Fields(t *testing.T) {
	evs, lines := render(t, "webfetch", `{"url":"https://manhwahub.to/private/path?token=SECRETQUERY"}`, true)
	require.Len(t, evs, 1)
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(lines)), &m))
	assert.Equal(t, map[string]any{
		"event": "agentd.tool_net", "app": "agentd", "stream": "tool-net",
		"ts_utc": "2027-01-02T21:23:00.000Z", "ts_pt": "2027-01-02T13:23:00.000-08:00",
		"workspace_id": "ws-1", "session": "amber-falcon-glides", "harness_session_id": "ses_abc",
		"task_id": "tsk-leisure-cyclone-sings", "tool": "webfetch", "kind": "fetch",
		"host": "manhwahub.to", "port": float64(443), "result": "error", "call_id": "call_1",
	}, m, "the audit line carries exactly these fields")
}

func TestEvents_PTHandlesDST(t *testing.T) {
	evs := Events(Call{At: time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC), Class: Classification{Network: true, Kind: KindFetch}})
	require.Len(t, evs, 1)
	assert.Equal(t, "2026-07-01T05:00:00.000-07:00", evs[0].TsPT)
}

func TestEvents_IdentifierFieldsCannotCarryText(t *testing.T) {
	evs := Events(Call{Tool: "web fetch\n{\"x\":1}", Session: "a b", Class: Classification{Network: true}})
	require.Len(t, evs, 1)
	assert.Equal(t, "web_fetch___x_:1_", evs[0].Tool)
	assert.Equal(t, "a_b", evs[0].Session)
}
