package handlers

// tsk-thematic-verdict-wiggles regression pins (2026-12-12 live exercise:
// ERROR-MESSAGES.md item 2, REPORT.md §C bug 3).
//
// The defect class: a webhook trigger whose target workflow was deleted.
// triggers.workflow_id is FK ON DELETE SET NULL (migration 000020), so the
// delete silently converts the workflow-mode trigger into a targetless
// "routine" row (workflow_id NULL, workspace_id NULL — create refuses
// workflowId+workspaceId together — and no routine payload, since script
// is refused for workflow targets). The pre-fix receiver then answered a
// correctly-signed delivery with the routine path's 500
// "routine trigger missing workspaceId" — a message that misclassifies a
// workflow-mode trigger as a routine — and minted NO fire row, so
// trigger_fires showed no trace of the failed delivery. The cron and
// drain paths already mint failed trigger_has_no_target rows for the same
// state (#1440 / #1473 gap 1); the receiver was the only blind door.
//
// Born-red on main: both table rows fail (500 + no fire row on main);
// green on the fix branch.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// TestWebhookReceiver_OrphanedWorkflowTarget is the class-level pin for
// the orphaned-workflow delivery: every row must return the descriptive
// 4xx and mint the failed fire row carrying the typed reason.
func TestWebhookReceiver_OrphanedWorkflowTarget(t *testing.T) {
	for _, tc := range []struct {
		name           string
		workflowID     *string // nil = the FK-nulled orphan (live-repro shape); set = dangling reference the store cannot resolve
		wantActionType string  // the fire row mirrors the trigger's shape at fire time (scheduler parity)
		wantIDNamed    string  // the id the message/actionResult can name (only when the reference survives)
	}{
		{
			name:           "fk-nulled orphan — the live-repro shape (workflow deleted, workflow_id SET NULL)",
			workflowID:     nil,
			wantActionType: "routine", // targetless by delivery time — same shape the #1440 cron guard records
			wantIDNamed:    "",        // the FK already cleared the reference; the id is unrecoverable
		},
		{
			name:           "dangling reference — workflow_id survives, the store lookup misses",
			workflowID:     strPtrWF("wf-gone"),
			wantActionType: "run_workflow", // the row still names a workflow target at fire time
			wantIDNamed:    "wf-gone",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockWebhookReceiverStore()
			secret := "s"
			store.webhooks["hook-1"] = &wf.WebhookRow{
				ID: "hook-1", TriggerID: "t1",
				SecretCipher: []byte("enc"), IdempotencyMode: types.WebhookIdempotencyDisabled,
			}
			// The post-deletion row: workflow_id NULL (FK SET NULL) or
			// dangling, workspace_id NULL (workflow-mode triggers never
			// carry one), no routine payload (script is refused for
			// workflow targets at create).
			store.triggers["t1"] = &wf.TriggerRow{
				ID: "t1", OwnerType: "user", OwnerID: "u1",
				Enabled: true, SourceType: types.TriggerSourceWebhook,
				WorkflowID: tc.workflowID, WorkspaceID: nil,
			}
			// No workflow row seeded: deleted (orphan) / unresolvable (dangling).

			r := setupWebhookRouter(t, store, &mockDecryptor{secret: secret})

			body := `{"event":"push"}`
			req := httptest.NewRequest("POST", "/api/v1/hooks/t1", bytes.NewBufferString(body))
			req.Header.Set("X-Hub-Signature-256", makeHMAC([]byte(body), []byte(secret)))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			// A descriptive 4xx — 410 Gone: the target workflow existed and
			// was deliberately deleted; retrying the delivery cannot fix
			// that, and 404 would read never-existed (colliding with the
			// receiver's own hook-not-found). Never the routine-path 500 the
			// live repro caught.
			assert.Equal(t, http.StatusGone, w.Code,
				"an orphaned target is a permanent sender-side condition — 410, not the misclassified routine 500")
			assert.Contains(t, w.Body.String(), "target workflow", "the message names the missing target class")
			assert.Contains(t, w.Body.String(), "no longer exists")
			if tc.wantIDNamed != "" {
				assert.Contains(t, w.Body.String(), tc.wantIDNamed,
					"the message names the missing workflow when the reference survives")
			}

			// The audit row the live bug never minted: a failed fire row
			// whose actionResult carries the typed reason.
			require.Len(t, store.recordedFires, 1,
				"exactly one failed fire row — the delivery must not vanish from trigger_fires")
			fire := store.recordedFires[0]
			assert.Equal(t, "failed", fire.Status, "the orphaned delivery is a FAILED fire, not silence")
			assert.Equal(t, "webhook", fire.SourceType)
			assert.Equal(t, tc.wantActionType, fire.ActionType,
				"the audit row mirrors the trigger's shape at fire time (scheduler-path parity)")
			assert.Contains(t, string(fire.ActionResult), "target_workflow_missing",
				"the typed reason names the missing target class")
			if tc.wantIDNamed != "" {
				assert.Contains(t, string(fire.ActionResult), tc.wantIDNamed,
					"the actionResult names the missing workflow when the reference survives")
			}
			assert.NotNil(t, fire.CompletedAt, "a rejected delivery is terminal at mint")
			assert.Empty(t, store.recordedRuns, "no run can be minted against a deleted workflow")

			// Stay armed — the recorded decision (see the PR description):
			// the deleted workflow is a platform-state problem, not the
			// trigger's health; the 410 already tells the sender to stop, so
			// the auto-disable circuit is never fed by this class and the
			// failures stay visible in the audit.
			assert.Equal(t, 0, store.triggerFail["t1"],
				"stay armed: no failure accounting on the orphaned-workflow class")
			assert.False(t, store.disabled["t1"],
				"stay armed: orphaned deliveries never auto-disable the trigger")
		})
	}
}

// TestWebhookReceiver_OrphanWithDeadPrompt_ReviewRound1 is the
// round-1 review finding's pin (finding orphan-dead-payload-misclassified,
// probe-verified on the round-0 head): a workflow-mode trigger created
// WITH a prompt — API-permitted pre-gate, stored unconditionally at
// triggers.go create/update — becomes an orphan-with-payload after the FK
// SET NULLs workflow_id, and its delivery must NOT fall back to the
// misclassified routine 500 with zero fire rows (the exact defect class
// this PR eliminates). The create/update boundary gates now refuse the
// shape going forward; this pin guards the legacy rows the receiver still
// serves: 410 + the failed fire row.
func TestWebhookReceiver_OrphanWithDeadPrompt_ReviewRound1(t *testing.T) {
	store := newMockWebhookReceiverStore()
	secret := "s"
	store.webhooks["hook-1"] = &wf.WebhookRow{
		ID: "hook-1", TriggerID: "t1",
		SecretCipher: []byte("enc"), IdempotencyMode: types.WebhookIdempotencyDisabled,
	}
	// The probe's post-deletion row: workflow deleted (FK SET NULL —
	// workflow_id gone), workspace never set (workflow-mode), and the
	// dead prompt the pre-gate create API stored and never executed.
	store.triggers["t1"] = &wf.TriggerRow{
		ID: "t1", OwnerType: "user", OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceWebhook,
		WorkflowID: nil, WorkspaceID: nil,
		Prompt: "never executed — the DAG carries its own nodes",
	}

	r := setupWebhookRouter(t, store, &mockDecryptor{secret: secret})

	body := `{"event":"push"}`
	req := httptest.NewRequest("POST", "/api/v1/hooks/t1", bytes.NewBufferString(body))
	req.Header.Set("X-Hub-Signature-256", makeHMAC([]byte(body), []byte(secret)))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.NotEqual(t, http.StatusInternalServerError, w.Code,
		"the round-0 defect: the orphan-with-payload delivery fell into the routine branch and 500'd")
	assert.Equal(t, http.StatusGone, w.Code,
		"an orphan-with-payload is the ambiguous targetless class — a permanent 410, never the routine 500")
	assert.NotContains(t, w.Body.String(), "routine trigger missing workspaceId",
		"the misclassified routine message is gone for this shape")
	require.Len(t, store.recordedFires, 1,
		"the failed fire row exists — the round-0 head minted ZERO rows for this probe")
	fire := store.recordedFires[0]
	assert.Equal(t, "failed", fire.Status)
	assert.Contains(t, string(fire.ActionResult), "trigger_has_no_target",
		"the engine's own typed reason for the targetless row")
	assert.Empty(t, store.recordedRuns)
	assert.Equal(t, 0, store.triggerFail["t1"], "stay armed: no failure accounting")
	assert.False(t, store.disabled["t1"], "stay armed: never auto-disabled")
}

// TestWebhookReceiver_TargetlessWithPayload_UnionClass pins the
// payload-bearing targetless row — the AMBIGUOUS class the row cannot
// self-classify: a genuine routine trigger whose workspace was deleted
// (its workspace_id FK is ON DELETE SET NULL too), or a legacy pre-gate
// orphan whose dead prompt survived the workflow deletion. Both take the
// union exit: 410 with the honest message, the failed fire row carrying
// the engine's own #1440 vocabulary for exactly this row, distinct from
// the workflow-class message — never the round-0 routine 500, never
// silence in the audit.
func TestWebhookReceiver_TargetlessWithPayload_UnionClass(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload func(row *wf.TriggerRow)
	}{
		{
			name:    "prompt-bearing — genuine routine (workspace deleted) or legacy orphan (round-1 probe shape)",
			payload: func(row *wf.TriggerRow) { row.Prompt = "summarize the delivery body" },
		},
		{
			name:    "script-path-bearing routine",
			payload: func(row *wf.TriggerRow) { row.ScriptPath = "/bin/notify" },
		},
		{
			name:    "agent-bearing routine",
			payload: func(row *wf.TriggerRow) { row.Agent = "default" },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMockWebhookReceiverStore()
			secret := "s"
			store.webhooks["hook-1"] = &wf.WebhookRow{
				ID: "hook-1", TriggerID: "t1",
				SecretCipher: []byte("enc"), IdempotencyMode: types.WebhookIdempotencyDisabled,
			}
			store.triggers["t1"] = &wf.TriggerRow{
				ID: "t1", OwnerType: "user", OwnerID: "u1",
				Enabled: true, SourceType: types.TriggerSourceWebhook,
				WorkflowID: nil, WorkspaceID: nil,
			}
			tc.payload(store.triggers["t1"])

			r := setupWebhookRouter(t, store, &mockDecryptor{secret: secret})

			body := `{"event":"push"}`
			req := httptest.NewRequest("POST", "/api/v1/hooks/t1", bytes.NewBufferString(body))
			req.Header.Set("X-Hub-Signature-256", makeHMAC([]byte(body), []byte(secret)))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			assert.Equal(t, http.StatusGone, w.Code,
				"the ambiguous targetless row is a permanent condition — 410, not the round-0 routine 500")
			var resp map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			assert.Equal(t,
				"trigger has no target — the workflow it referenced was deleted or its workspace is gone; delete or retarget the trigger",
				resp["error"], "the honest union message (the row cannot tell which target died)")
			assert.NotContains(t, w.Body.String(), "target workflow no longer exists",
				"distinct from the workflow-class message — the two targetless classes never share a message")
			assert.NotContains(t, w.Body.String(), "routine trigger missing workspaceId",
				"the retired misclassified message never returns for a targetless row")

			require.Len(t, store.recordedFires, 1,
				"exactly one failed fire row — the audit trail the round-0 head never minted")
			fire := store.recordedFires[0]
			assert.Equal(t, "failed", fire.Status)
			assert.Equal(t, "webhook", fire.SourceType)
			assert.Equal(t, "routine", fire.ActionType, "the targetless row's shape — the #1440 cron guard's vocabulary")
			var result map[string]any
			require.NoError(t, json.Unmarshal(fire.ActionResult, &result))
			assert.Equal(t, "trigger_has_no_target", result["reason"],
				"the engine's typed reason for this exact row (audit parity with the cron/drain paths)")
			assert.Equal(t, "workflow deleted (FK set null) or routine missing workspace_id", result["hint"],
				"the engine's hint verbatim — one vocabulary across every fire door")
			assert.NotNil(t, fire.CompletedAt, "terminal at mint")
			assert.Empty(t, store.recordedRuns, "no run can be minted without a target")

			// Stay armed — the same recorded decision as the orphaned-workflow
			// class: the deleted target is platform state, the 410 already
			// stops senders, the failures stay visible in the audit.
			assert.Equal(t, 0, store.triggerFail["t1"], "stay armed: no failure accounting")
			assert.False(t, store.disabled["t1"], "stay armed: never auto-disabled")
		})
	}
}

// TestWebhookReceiver_OrphanedWorkflowTriggerMessageShape pins the exact
// wire vocabulary (the sender-facing contract the story asks to pin by
// test): 410 + the descriptive message + the typed actionResult.
func TestWebhookReceiver_OrphanedWorkflowTriggerMessageShape(t *testing.T) {
	store := newMockWebhookReceiverStore()
	secret := "s"
	store.webhooks["hook-1"] = &wf.WebhookRow{
		ID: "hook-1", TriggerID: "t1",
		SecretCipher: []byte("enc"), IdempotencyMode: types.WebhookIdempotencyDisabled,
	}
	store.triggers["t1"] = &wf.TriggerRow{
		ID: "t1", OwnerType: "user", OwnerID: "u1",
		Enabled: true, SourceType: types.TriggerSourceWebhook,
		WorkflowID: nil, WorkspaceID: nil, // the FK-nulled live-repro shape
	}

	r := setupWebhookRouter(t, store, &mockDecryptor{secret: secret})

	body := `{"event":"push"}`
	req := httptest.NewRequest("POST", "/api/v1/hooks/t1", bytes.NewBufferString(body))
	req.Header.Set("X-Hub-Signature-256", makeHMAC([]byte(body), []byte(secret)))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusGone, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "target workflow no longer exists; delete or retarget the trigger", resp["error"])

	require.Len(t, store.recordedFires, 1)
	var result map[string]any
	require.NoError(t, json.Unmarshal(store.recordedFires[0].ActionResult, &result))
	assert.Equal(t, "target_workflow_missing", result["reason"])
	assert.NotEmpty(t, result["hint"], "the hint carries the remediation guidance")
}
