// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

// Org-scope automation history/rotation wire test (tsk-crimson-border-
// scores, code dive 2026-12-31): OrgListFires, OrgRotateWebhookSecret and
// OrgListRuns were implemented and owner-scoped but never routed, so an
// org admin could not rotate a leaked webhook secret or read fire/run
// history. This drives raw HTTP through the PRODUCTION NewRouter (the
// AuthMiddleware + OrgAdminGuard groups, the real Triggers/Workflows/
// WebhookReceiver handlers) over an in-memory automation store, pinning:
//
//   - an org admin gets 200 on each route;
//   - a non-admin org member gets 403 (OrgAdminGuard);
//   - another org's trigger/workflow id, named under the caller's org,
//     gets 404 (the handler's owner scope);
//   - a rotation invalidates the old webhook secret at the public
//     receiver (/api/v1/hooks/:webhookId) and the new one validates.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	apilogger "github.com/lenaxia/llmsafespaces/api/internal/logger"
	imocks "github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

const (
	orgAutoOrgA   = "org-a"
	orgAutoOrgB   = "org-b"
	orgAutoAdminA = "admin-a"
	orgAutoMember = "member-a"
	orgAutoAdminB = "admin-b"
	orgAutoTrigA  = "11111111-1111-4111-8111-111111111111"
	orgAutoTrigB  = "22222222-2222-4222-8222-222222222222"
	orgAutoWfA    = "33333333-3333-4333-8333-333333333333"
	orgAutoWfB    = "44444444-4444-4444-8444-444444444444"
)

// perOrgAdminStore makes OrgAdminGuard's IsOrgAdmin org-aware (the shared
// fakeOrgStore keys membership by user only).
type perOrgAdminStore struct {
	*fakeOrgStore
	roles map[[2]string]string // {orgID, userID} → role
}

func (s *perOrgAdminStore) IsOrgAdmin(_ context.Context, orgID, userID string) (bool, error) {
	return s.roles[[2]string{orgID, userID}] == "admin", nil
}

func (s *perOrgAdminStore) IsOrgMember(_ context.Context, orgID, userID string) (bool, error) {
	_, ok := s.roles[[2]string{orgID, userID}]
	return ok, nil
}

// memAutomationStore is an in-memory automation store. The nil embedded
// *wf.Store supplies the rest of the handler method sets: any verb this
// test does not override panics, failing the test loudly.
type memAutomationStore struct {
	*wf.Store
	triggers  map[string]*wf.TriggerRow
	webhooks  map[string]*wf.WebhookRow // by trigger id
	workflows map[string]*wf.WorkflowRow
	fires     map[string][]*wf.TriggerFireRow
	runs      map[string][]*wf.WorkflowRunRow
}

func (s *memAutomationStore) GetTrigger(_ context.Context, ownerType, ownerID, id string) (*wf.TriggerRow, error) {
	t, ok := s.triggers[id]
	if !ok || t.OwnerType != ownerType || t.OwnerID != ownerID {
		return nil, wf.ErrNotFound
	}
	return t, nil
}

func (s *memAutomationStore) GetTriggerByID(_ context.Context, id string) (*wf.TriggerRow, error) {
	t, ok := s.triggers[id]
	if !ok {
		return nil, wf.ErrNotFound
	}
	return t, nil
}

func (s *memAutomationStore) GetWebhookByTriggerID(_ context.Context, id string) (*wf.WebhookRow, error) {
	h, ok := s.webhooks[id]
	if !ok {
		return nil, wf.ErrNotFound
	}
	return h, nil
}

func (s *memAutomationStore) UpdateWebhookSecret(_ context.Context, id string, cipher []byte, keyVersion int) error {
	h, ok := s.webhooks[id]
	if !ok {
		return wf.ErrNotFound
	}
	h.SecretCipher, h.KeyVersion = cipher, keyVersion
	return nil
}

func (s *memAutomationStore) ListTriggerFires(_ context.Context, id string, _, _ int) ([]*wf.TriggerFireRow, error) {
	return s.fires[id], nil
}

func (s *memAutomationStore) CreateTriggerFire(_ context.Context, row *wf.TriggerFireRow) error {
	s.fires[row.TriggerID] = append(s.fires[row.TriggerID], row)
	return nil
}

func (s *memAutomationStore) GetWorkflow(_ context.Context, ownerType, ownerID, id string) (*wf.WorkflowRow, error) {
	w, ok := s.workflows[id]
	if !ok || w.OwnerType != ownerType || w.OwnerID != ownerID {
		return nil, wf.ErrNotFound
	}
	return w, nil
}

func (s *memAutomationStore) ListWorkflowRuns(_ context.Context, id string, _, _ int) ([]*wf.WorkflowRunRow, error) {
	return s.runs[id], nil
}

// identityCipher stands in for the KEK provider: ciphertext = "enc:" + plaintext.
type identityCipher struct{}

func (identityCipher) Encrypt(_ context.Context, p []byte) ([]byte, error) {
	return append([]byte("enc:"), p...), nil
}

func (identityCipher) Decrypt(_ context.Context, c []byte) ([]byte, error) {
	return []byte(strings.TrimPrefix(string(c), "enc:")), nil
}

func newOrgAutomationStore() *memAutomationStore {
	now := time.Now().UTC()
	s := &memAutomationStore{
		triggers:  map[string]*wf.TriggerRow{},
		webhooks:  map[string]*wf.WebhookRow{},
		workflows: map[string]*wf.WorkflowRow{},
		fires:     map[string][]*wf.TriggerFireRow{},
		runs:      map[string][]*wf.WorkflowRunRow{},
	}
	for _, tr := range []struct{ id, org string }{{orgAutoTrigA, orgAutoOrgA}, {orgAutoTrigB, orgAutoOrgB}} {
		// Disabled: a valid delivery is absorbed as a "skipped" fire (202)
		// without dispatching, isolating the signature check.
		s.triggers[tr.id] = &wf.TriggerRow{
			ID: tr.id, OwnerType: types.WorkflowOwnerOrg, OwnerID: tr.org,
			Name: "hook-" + tr.org, SourceType: types.TriggerSourceWebhook,
			Enabled: false, CreatedAt: now, UpdatedAt: now,
		}
		s.webhooks[tr.id] = &wf.WebhookRow{ID: tr.id, TriggerID: tr.id, SecretCipher: []byte("enc:whsec_old"), KeyVersion: 1}
		s.fires[tr.id] = []*wf.TriggerFireRow{{
			ID: "fire-" + tr.org, TriggerID: tr.id, SourceType: "webhook",
			InputEnvelope: json.RawMessage(`{}`), ActionType: "routine", Status: "completed", FiredAt: now,
		}}
	}
	for _, w := range []struct{ id, org string }{{orgAutoWfA, orgAutoOrgA}, {orgAutoWfB, orgAutoOrgB}} {
		s.workflows[w.id] = &wf.WorkflowRow{
			ID: w.id, OwnerType: types.WorkflowOwnerOrg, OwnerID: w.org,
			Name: "wf-" + w.org, Slug: "wf-" + w.org, SpecYAML: "x", SpecJSON: json.RawMessage(`{}`),
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		s.runs[w.id] = []*wf.WorkflowRunRow{{
			ID: "run-" + w.org, WorkflowID: w.id, SpecSnapshot: json.RawMessage(`{}`),
			Status: types.RunStatusSucceeded, CreatedAt: now, UpdatedAt: now,
		}}
	}
	return s
}

func newOrgAutomationRouter(t *testing.T, store *memAutomationStore) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	auth := &imocks.MockAuthMiddlewareService{}
	auth.On("AuthMiddleware").Return(gin.HandlerFunc(func(c *gin.Context) {
		hdr := c.GetHeader("Authorization")
		if !strings.HasPrefix(hdr, "Bearer ") || len(hdr) == len("Bearer ") {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		c.Set("userID", strings.TrimPrefix(hdr, "Bearer "))
		c.Next()
	})).Maybe()
	auth.On("GetUserID", mock.Anything).Return("").Maybe()
	met := &imocks.MockMetricsService{}
	met.On("RecordRequest", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	rl := &imocks.MockRateLimiterService{}
	rl.On("Allow", mock.Anything, mock.Anything, mock.Anything).Return(true).Maybe()

	orgs := &perOrgAdminStore{
		fakeOrgStore: &fakeOrgStore{memberRole: map[string]string{}},
		roles: map[[2]string]string{
			{orgAutoOrgA, orgAutoAdminA}: "admin",
			{orgAutoOrgA, orgAutoMember}: "member",
			{orgAutoOrgB, orgAutoAdminB}: "admin",
		},
	}
	log, err := apilogger.New(false, "error", "json")
	require.NoError(t, err)
	return NewRouter(&contractMockServices{auth: auth, met: met, rl: rl}, log, nil, RouterConfig{
		OrgsHandler:            handlers.NewOrgsHandler(orgs, auth),
		OrgTriggersHandler:     handlers.NewOrgTriggersHandler(store, nil, identityCipher{}),
		OrgWorkflowsHandler:    handlers.NewOrgWorkflowsHandler(store, nil),
		WebhookReceiverHandler: handlers.NewWebhookReceiverHandler(store, identityCipher{}, 0),
	})
}

func orgAutoCall(r http.Handler, bearer, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func orgAutoDeliver(r http.Handler, triggerID, secret string) *httptest.ResponseRecorder {
	body := `{"event":"push"}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hooks/"+triggerID, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestOrgAutomationRoutes_Wire(t *testing.T) {
	type rt struct{ method, pathA, pathCrossOrg string }
	routes := []rt{
		{http.MethodGet,
			"/api/v1/orgs/" + orgAutoOrgA + "/triggers/" + orgAutoTrigA + "/fires",
			"/api/v1/orgs/" + orgAutoOrgA + "/triggers/" + orgAutoTrigB + "/fires"},
		{http.MethodPost,
			"/api/v1/orgs/" + orgAutoOrgA + "/triggers/" + orgAutoTrigA + "/rotate-secret",
			"/api/v1/orgs/" + orgAutoOrgA + "/triggers/" + orgAutoTrigB + "/rotate-secret"},
		{http.MethodGet,
			"/api/v1/orgs/" + orgAutoOrgA + "/workflows/" + orgAutoWfA + "/runs",
			"/api/v1/orgs/" + orgAutoOrgA + "/workflows/" + orgAutoWfB + "/runs"},
	}

	for _, r := range routes {
		t.Run(r.method+" "+r.pathA, func(t *testing.T) {
			store := newOrgAutomationStore()
			router := newOrgAutomationRouter(t, store)

			w := orgAutoCall(router, "", r.method, r.pathA)
			assert.Equal(t, http.StatusUnauthorized, w.Code, "unauthenticated: %s", w.Body.String())

			w = orgAutoCall(router, orgAutoMember, r.method, r.pathA)
			assert.Equal(t, http.StatusForbidden, w.Code, "non-admin member: %s", w.Body.String())

			w = orgAutoCall(router, orgAutoAdminB, r.method, r.pathA)
			assert.Equal(t, http.StatusForbidden, w.Code, "admin of another org: %s", w.Body.String())

			w = orgAutoCall(router, orgAutoAdminA, r.method, r.pathCrossOrg)
			assert.Equal(t, http.StatusNotFound, w.Code, "other org's id under org A: %s", w.Body.String())

			// No refused call touched either org's webhook secret.
			assert.Equal(t, "enc:whsec_old", string(store.webhooks[orgAutoTrigA].SecretCipher))
			assert.Equal(t, "enc:whsec_old", string(store.webhooks[orgAutoTrigB].SecretCipher))

			w = orgAutoCall(router, orgAutoAdminA, r.method, r.pathA)
			require.Equal(t, http.StatusOK, w.Code, "org admin: %s", w.Body.String())
		})
	}

	t.Run("fires and runs bodies carry the org's own rows", func(t *testing.T) {
		router := newOrgAutomationRouter(t, newOrgAutomationStore())

		w := orgAutoCall(router, orgAutoAdminA, http.MethodGet, routes[0].pathA)
		require.Equal(t, http.StatusOK, w.Code)
		var fires struct {
			Fires []types.TriggerFireResponse `json:"fires"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &fires))
		require.Len(t, fires.Fires, 1)
		assert.Equal(t, "fire-"+orgAutoOrgA, fires.Fires[0].ID)

		w = orgAutoCall(router, orgAutoAdminA, http.MethodGet, routes[2].pathA)
		require.Equal(t, http.StatusOK, w.Code)
		var runs struct {
			Runs []types.WorkflowRunResponse `json:"runs"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &runs))
		require.Len(t, runs.Runs, 1)
		assert.Equal(t, "run-"+orgAutoOrgA, runs.Runs[0].ID)
	})

	t.Run("rotation invalidates the old webhook secret", func(t *testing.T) {
		store := newOrgAutomationStore()
		router := newOrgAutomationRouter(t, store)

		// Baseline: the current secret validates at the receiver.
		w := orgAutoDeliver(router, orgAutoTrigA, "whsec_old")
		require.Equal(t, http.StatusAccepted, w.Code, "old secret before rotation: %s", w.Body.String())

		w = orgAutoCall(router, orgAutoAdminA, http.MethodPost, routes[1].pathA)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var rot struct {
			WebhookSecret string `json:"webhookSecret"`
			WebhookURL    string `json:"webhookUrl"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rot))
		require.True(t, strings.HasPrefix(rot.WebhookSecret, "whsec_"), rot.WebhookSecret)
		assert.NotEqual(t, "whsec_old", rot.WebhookSecret)
		assert.Equal(t, "/api/v1/hooks/"+orgAutoTrigA, rot.WebhookURL)

		w = orgAutoDeliver(router, orgAutoTrigA, "whsec_old")
		assert.Equal(t, http.StatusUnauthorized, w.Code, "old secret after rotation: %s", w.Body.String())
		assert.Contains(t, w.Body.String(), "invalid_signature")

		w = orgAutoDeliver(router, orgAutoTrigA, rot.WebhookSecret)
		assert.Equal(t, http.StatusAccepted, w.Code, "new secret after rotation: %s", w.Body.String())

		// The other org's trigger is untouched.
		w = orgAutoDeliver(router, orgAutoTrigB, "whsec_old")
		assert.Equal(t, http.StatusAccepted, w.Code, "org B's secret: %s", w.Body.String())
	})
}
