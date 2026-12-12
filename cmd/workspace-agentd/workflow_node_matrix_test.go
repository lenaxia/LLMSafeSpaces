// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// The 2026-12-12 live exercise (automation-exercise/REPORT.md §A
// "Execution semantics") verified two node-level contract families the
// suite had only partial coverage for:
//
//   - condition node routing beyond the single-case arm: multi-case
//     FIRST-MATCH-WINS, all-false → otherwise, and "expression on a
//     missing key evaluates false → otherwise (no crash)". The
//     single-case match/miss arms are pinned by
//     TestWorkflowExecute_Condition / _ConditionOtherwise.
//
//   - the http node's output contract {status, headers, body(str),
//     duration_ms} against a live GET, and the dead-host failure
//     (run failed, node_failed, the Go dial error in detail).
//
// Both are class walks: one table per family, rows mapped to the
// exercise's verified behaviors.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func executeNodeJSON(t *testing.T, body string) (int, *httptest.ResponseRecorder) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/workflow/node/execute", strings.NewReader(body))
	req.SetBasicAuth("opencode", mcpTestPassword)
	w := httptest.NewRecorder()
	workflowExecuteHandler(mcpTestPassword)(w, req)
	return w.Code, w
}

func TestWorkflowExecute_ConditionSemanticsMatrix(t *testing.T) {
	cases := []struct {
		name       string
		conditions string
		input      string
		wantBranch string
	}{
		{
			name:       "multi-case: first match wins over a later true case",
			conditions: `[{"id":"first","expression":"input.n == 2"},{"id":"second","expression":"input.n > 1"}]`,
			input:      `{"n":2}`,
			wantBranch: "first",
		},
		{
			name:       "multi-case: first false, second true → second",
			conditions: `[{"id":"first","expression":"input.n == 1"},{"id":"second","expression":"input.n == 2"}]`,
			input:      `{"n":2}`,
			wantBranch: "second",
		},
		{
			name:       "all cases false → otherwise",
			conditions: `[{"id":"a","expression":"input.n == 1"},{"id":"b","expression":"input.n == 3"}]`,
			input:      `{"n":2}`,
			wantBranch: "otherwise",
		},
		{
			name:       "missing key evaluates false → otherwise (no crash)",
			conditions: `[{"id":"a","expression":"input.n == 1"}]`,
			input:      `{}`,
			wantBranch: "otherwise",
		},
		{
			name:       "malformed expression is skipped, never a crash → otherwise",
			conditions: `[{"id":"a","expression":"input.(("}]`,
			input:      `{"n":1}`,
			wantBranch: "otherwise",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"nodeId":"c1","nodeType":"condition","spec":{"conditions":%s},"input":%s}`, tc.conditions, tc.input)
			code, w := executeNodeJSON(t, body)
			if code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", code, w.Body.String())
			}
			var resp workflowExecuteResponse
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("response unparseable: %v (%s)", err, w.Body.String())
			}
			if resp.Branch != tc.wantBranch {
				t.Fatalf("branch = %q, want %q", resp.Branch, tc.wantBranch)
			}
		})
	}
}

func TestWorkflowExecute_HTTPNodeOutputContract(t *testing.T) {
	t.Run("live GET: the output contract {status, headers, body, duration_ms}", func(t *testing.T) {
		const payload = `hello-http-matrix`
		stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Probe", "matrix")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(payload))
		}))
		defer stub.Close()

		body := fmt.Sprintf(`{"nodeId":"h1","nodeType":"http","spec":{"method":"GET","url":%q}}`, stub.URL)
		code, w := executeNodeJSON(t, body)
		if code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", code, w.Body.String())
		}
		var resp workflowExecuteResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("response unparseable: %v (%s)", err, w.Body.String())
		}

		var out struct {
			Status     int               `json:"status"`
			Headers    map[string]string `json:"headers"`
			Body       string            `json:"body"`
			DurationMs *int              `json:"duration_ms"`
		}
		if err := json.Unmarshal(resp.Output, &out); err != nil {
			t.Fatalf("http node output must be the contract object, got %s (%v)", resp.Output, err)
		}
		if out.Status != http.StatusOK {
			t.Fatalf("status = %d, want 200", out.Status)
		}
		if got := out.Headers["X-Probe"]; got != "matrix" {
			t.Fatalf("headers must surface the response's headers (X-Probe), got %+v", out.Headers)
		}
		if out.Body != payload {
			t.Fatalf("body must be a STRING field, got %q", out.Body)
		}
		if out.DurationMs == nil || *out.DurationMs < 0 {
			t.Fatalf("duration_ms must be a non-negative number, got %+v", out.DurationMs)
		}
	})

	t.Run("non-2xx surfaces in status (the node does not fail on 404)", func(t *testing.T) {
		stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		defer stub.Close()

		body := fmt.Sprintf(`{"nodeId":"h1","nodeType":"http","spec":{"method":"GET","url":%q}}`, stub.URL)
		code, w := executeNodeJSON(t, body)
		if code != http.StatusOK {
			t.Fatalf("expected 200 success envelope, got %d: %s", code, w.Body.String())
		}
		var resp workflowExecuteResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("response unparseable: %v (%s)", err, w.Body.String())
		}
		var out struct {
			Status int `json:"status"`
		}
		if err := json.Unmarshal(resp.Output, &out); err != nil {
			t.Fatalf("output unparseable: %v", err)
		}
		if out.Status != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (the response code surfaces in the contract)", out.Status)
		}
	})

	t.Run("dead host: script_failed with the dial error in detail", func(t *testing.T) {
		// Bind then close: a port that is provably listening-nowhere —
		// the deterministic dead host.
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL
		dead.Close()

		body := fmt.Sprintf(`{"nodeId":"h1","nodeType":"http","spec":{"method":"GET","url":%q}}`, deadURL)
		code, w := executeNodeJSON(t, body)
		if code != http.StatusOK {
			t.Fatalf("expected 200 (error rides the envelope), got %d: %s", code, w.Body.String())
		}
		var resp workflowExecuteError
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("error envelope unparseable: %v (%s)", err, w.Body.String())
		}
		if resp.ErrorCode != "script_failed" {
			t.Fatalf("dead host must answer the script_failed code (the node_failed class at run level), got %q", resp.ErrorCode)
		}
		if !strings.Contains(resp.Detail, "dial") {
			t.Fatalf("the detail must carry the Go dial error, got %q", resp.Detail)
		}
	})
}
