// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workflows

// Ledger item 4 regression: an http-node failure must carry an
// http-specific error code (http_request_failed), not the scriptwrap
// runtime's generic script_failed — http nodes dispatch through the
// script envelope, so agentd reports them with the runtime's code, and
// anything keyed on error codes bucketed http failures with script
// failures. The remap is node-type-aware and preserves the underlying
// error text verbatim. Born-red on the pre-sweep code: the node run
// stored script_failed and the run detail read
// "node h failed: script_failed: Get ...".

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// httpSpec is a one-node DAG whose http node cannot connect.
func httpSpec() json.RawMessage {
	return json.RawMessage(`{"nodes":[{"id":"h","type":"http","data":{"url":"http://127.0.0.1:9/ping"}}],"edges":[]}`)
}

// ledgerHTTPDetail is the agentd-reported detail for a dead host — the
// Go dial error, verbatim.
const ledgerHTTPDetail = `Get "http://127.0.0.1:9/ping": dial tcp 127.0.0.1:9: connect: connection refused`

// nodeErrCode resolves the recorded error code for a run's node by node
// id (CreateNodeRun rows carry the node id; UpdateNodeRunStatus is keyed
// by node run id).
func nodeErrCode(store *mockStore, runID, nodeID string) (string, bool) {
	for _, nr := range store.nodeRuns {
		if nr.WorkflowRunID == runID && nr.NodeID == nodeID {
			code, ok := store.nodeErrCodes[nr.ID]
			return code, ok
		}
	}
	return "", false
}

func TestReconciler_Ledger4_HTTPNodeErrorCode(t *testing.T) {
	store := newMockStore()
	agentd := newMockAgentd()
	// agentd reports the http node through the scriptwrap dispatch
	// envelope: script_failed + the Go dial error.
	agentd.errCodes["h"] = "script_failed"
	agentd.errDetails["h"] = ledgerHTTPDetail
	store.addRun("run-http", "wf-1", "ws-1", httpSpec(), json.RawMessage(`{}`), "")
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
	rec.canceledRuns = make(map[string]struct{})

	runEngine(t, rec, store)

	if store.statuses["run-http"] != types.RunStatusFailed {
		t.Fatalf("run must fail: %s", store.statuses["run-http"])
	}
	if got := store.runErrCodes["run-http"]; got != types.RunErrorCodeNodeFailed {
		t.Fatalf("run error code = %q, want node_failed", got)
	}
	// The run detail names the http-specific code and preserves the
	// underlying error text verbatim.
	wantDetail := fmt.Sprintf("node h failed: http_request_failed: %s", ledgerHTTPDetail)
	var errMsg map[string]string
	if err := json.Unmarshal([]byte(store.runErrMsgs["run-http"]), &errMsg); err != nil {
		t.Fatalf("run error envelope: %v", err)
	}
	if errMsg["error"] != wantDetail {
		t.Fatalf("run detail = %q\n want %q", errMsg["error"], wantDetail)
	}
	// The node run's machine-readable code is http_request_failed.
	if code, ok := nodeErrCode(store, "run-http", "h"); !ok || code != "http_request_failed" {
		t.Fatalf("node error code = %q (found=%v), want http_request_failed", code, ok)
	}
}

// Control: a SCRIPT node failing with script_failed keeps script_failed —
// the remap is node-type-aware, never a blanket rewrite.
func TestReconciler_Ledger4_ScriptNodeKeepsScriptFailed(t *testing.T) {
	store := newMockStore()
	agentd := newMockAgentd()
	agentd.errCodes["start"] = "script_failed"
	agentd.errDetails["start"] = "Traceback (most recent call last): boom"
	store.addRun("run-script", "wf-1", "ws-1", linearSpec(), json.RawMessage(`{}`), "")
	rec := &Reconciler{Store: store, AgentdClient: agentd, Activator: &mockActivator{}, Logger: noopLogger{}}
	rec.canceledRuns = make(map[string]struct{})

	runEngine(t, rec, store)

	if store.statuses["run-script"] != types.RunStatusFailed {
		t.Fatalf("run must fail: %s", store.statuses["run-script"])
	}
	if code, ok := nodeErrCode(store, "run-script", "start"); !ok || code != "script_failed" {
		t.Fatalf("script node error code = %q (found=%v), want script_failed", code, ok)
	}
	var errMsg map[string]string
	if err := json.Unmarshal([]byte(store.runErrMsgs["run-script"]), &errMsg); err != nil {
		t.Fatalf("run error envelope: %v", err)
	}
	if want := "node start failed: script_failed: Traceback (most recent call last): boom"; errMsg["error"] != want {
		t.Fatalf("run detail = %q\n want %q", errMsg["error"], want)
	}
}
