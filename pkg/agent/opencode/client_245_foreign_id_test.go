// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// Session anti-entropy S1: an id the bound 2.x harness can never hold
// (the 32-hex pi-format rows) gets the definitive not-found verdict on
// the probe and the idempotent miss on the delete. Anything else the
// wire answers (a transport failure, a 5xx, a 400 on another field)
// stays indeterminate.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
)

// recordedForeignIDBody is the 2.5.1 answer to GET and DELETE
// /api/session/<32-hex>, recorded live (session-antientropy repro).
const recordedForeignIDBody = `{"_tag":"InvalidRequestError","message":"Expected a string starting with \"ses\"\n  at [\"sessionID\"]","kind":"Params"}`

const foreignHexID = "272e82a95f974050bf88ba3a04fed702"

func TestClassifyV2Error_SessionIDParamRejection_IsNotFound(t *testing.T) {
	err := classifyV2Error("GET /api/session/"+foreignHexID, http.StatusBadRequest, []byte(recordedForeignIDBody))
	if !errors.Is(err, agent.ErrSessionNotFound) {
		t.Fatalf("the recorded sessionID-param 400 must classify as not-found, got: %v", err)
	}
	if !v2StatusIs(err, http.StatusBadRequest) {
		t.Fatalf("the carrier keeps the wire status 400: %v", err)
	}
}

func TestClassifyV2Error_OtherInvalidRequests_StayUntyped(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"query param":          {400, `{"_tag":"InvalidRequestError","message":"Expected a value less than or equal to 200\n  at [\"limit\"]","kind":"Query"}`},
		"payload field":        {400, `{"_tag":"InvalidRequestError","message":"Missing key\n  at [\"model\"][\"id\"]","kind":"Payload"}`},
		"another path param":   {400, `{"_tag":"InvalidRequestError","message":"Expected a string starting with \"msg\"\n  at [\"messageID\"]","kind":"Params"}`},
		"nested under session": {400, `{"_tag":"InvalidRequestError","message":"Expected a string\n  at [\"sessionID\"][\"x\"]","kind":"Params"}`},
		"untagged params":      {400, `{"message":"Expected a string starting with \"ses\"\n  at [\"sessionID\"]","kind":"Params"}`},
		"5xx with the body":    {500, recordedForeignIDBody},
	} {
		t.Run(name, func(t *testing.T) {
			err := classifyV2Error("GET /api/session/x", tc.status, []byte(tc.body))
			if errors.Is(err, agent.ErrSessionNotFound) {
				t.Fatalf("must stay indeterminate (not not-found): %v", err)
			}
		})
	}
}

// foreignIDServer replays the recorded 2.5.1 wire for one session
// route: non-ses ids get the Params 400; status overrides everything
// else when set.
func foreignIDServer(t *testing.T, status int) *v245TestServer {
	t.Helper()
	ts := new245TestServer(t, "pw", true)
	h := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"_tag":"UnknownError","message":"upstream"}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(recordedForeignIDBody))
	}
	ts.handlers["GET /api/session/"+foreignHexID] = h
	ts.handlers["DELETE /api/session/"+foreignHexID] = h
	return ts
}

func TestSessionGetV2_ForeignID_DefinitiveNotFound(t *testing.T) {
	ts := foreignIDServer(t, 0)
	c := NewClient(ts.server.URL, "pw", nil)
	_, err := c.SessionGetV2(context.Background(), foreignHexID)
	if !errors.Is(err, agent.ErrSessionNotFound) {
		t.Fatalf("GET on an id the harness can never hold must be not-found, got: %v", err)
	}
}

func TestSessionDeleteV2_ForeignID_IdempotentMiss(t *testing.T) {
	ts := foreignIDServer(t, 0)
	c := NewClient(ts.server.URL, "pw", nil)
	if err := c.SessionDeleteV2(context.Background(), foreignHexID); err != nil {
		t.Fatalf("DELETE on an id the harness can never hold must be the idempotent miss, got: %v", err)
	}
	if ts.lastPath != "/api/session/"+foreignHexID {
		t.Fatalf("the delete must reach the wire, last path %q", ts.lastPath)
	}
}

// Pin (S1 criterion 3): a 5xx or a transport failure is never a
// not-found verdict on either route, and the delete reports it.
func TestSessionV2_TransportAnd5xx_StayIndeterminate(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
		ts := foreignIDServer(t, status)
		c := NewClient(ts.server.URL, "pw", nil)
		if _, err := c.SessionGetV2(context.Background(), foreignHexID); err == nil || errors.Is(err, agent.ErrSessionNotFound) {
			t.Fatalf("GET %d must be an indeterminate error, got: %v", status, err)
		}
		if err := c.SessionDeleteV2(context.Background(), foreignHexID); err == nil || errors.Is(err, agent.ErrSessionNotFound) {
			t.Fatalf("DELETE %d must be an indeterminate error, got: %v", status, err)
		}
	}

	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	c := NewClient(url, "pw", nil)
	if _, err := c.SessionGetV2(context.Background(), foreignHexID); err == nil || errors.Is(err, agent.ErrSessionNotFound) {
		t.Fatalf("GET transport failure must be an indeterminate error, got: %v", err)
	}
	if err := c.SessionDeleteV2(context.Background(), foreignHexID); err == nil || errors.Is(err, agent.ErrSessionNotFound) {
		t.Fatalf("DELETE transport failure must be an indeterminate error, got: %v", err)
	}
}
