// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

// opencode_v2_store_fake_test.go — the handler e2e pins' opencode 2.x
// pod: the generation probe (GET /api/info → 200 JSON {"version"}), the
// cursored message store (GET /api/session/:id/message — newest-first
// in the {data, cursor} envelope, ?limit + ?cursor paging), the session
// row (GET /api/session/:id — idle) and the active registry (GET
// /api/session/active — empty). The wire is the pinned 2.4.5 route
// surface the adapter's 2.x arms ride (opencode 1.x is refused at
// resolve).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// v2StorePageDefault is the store route's page size when the caller
// sends no ?limit (the adapter always sends one).
const v2StorePageDefault = 50

// v2StoreFake is the fake pod's state: the session's records in
// CHRONOLOGICAL order (the route serves them newest-first), and the
// message-route queries it answered.
type v2StoreFake struct {
	mu          sync.Mutex
	records     []string
	messageHits []string // raw query of each GET /api/session/:id/message
}

// hits returns the raw queries the message route answered, in order.
func (f *v2StoreFake) hits() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.messageHits...)
}

// newV2StoreBackend starts the fake 2.x pod serving records
// (chronological raw JSON store records). Paging follows the live
// 2.4.5 termination semantics: every NON-EMPTY page carries a non-null
// cursor (even the one that covers the rest of the store); the empty
// page after the last record carries cursor.next = null.
func newV2StoreBackend(t *testing.T, records []string) (*httptest.Server, *v2StoreFake) {
	t.Helper()
	f := &v2StoreFake{records: records}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && path == "/api/info":
			_, _ = w.Write([]byte(`{"version":"2.4.5"}`))
		case r.Method == http.MethodGet && path == "/api/session/active":
			_, _ = w.Write([]byte(`{"data":{}}`))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/session/") && strings.HasSuffix(path, "/message"):
			f.serveMessages(w, r)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/session/"):
			sid := strings.TrimPrefix(path, "/api/session/")
			_, _ = fmt.Fprintf(w, `{"data":{"id":%q,"title":"","time":{"created":1786400000000,"updated":1786400000000,"busy":1786400000000,"idle":1786400000001}}}`, sid)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, f
}

func (f *v2StoreFake) serveMessages(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.messageHits = append(f.messageHits, r.URL.RawQuery)
	n := len(f.records)
	newestFirst := make([]string, n)
	for i, rec := range f.records {
		newestFirst[n-1-i] = rec
	}
	f.mu.Unlock()

	limit := v2StorePageDefault
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 || v > 200 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"_tag":"InvalidRequestError","message":"limit out of range","kind":"Query"}`))
			return
		}
		limit = v
	}
	offset := 0
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		v, err := strconv.Atoi(strings.TrimPrefix(raw, "c"))
		if err != nil || v < 0 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"_tag":"InvalidRequestError","message":"bad cursor","kind":"Query"}`))
			return
		}
		offset = v
	}
	if offset > n {
		offset = n
	}
	end := offset + limit
	if end > n {
		end = n
	}
	page := newestFirst[offset:end]
	next := "null"
	if len(page) > 0 {
		next = strconv.Quote("c" + strconv.Itoa(end))
	}
	_, _ = w.Write([]byte(`{"data":[` + strings.Join(page, ",") + `],"cursor":{"next":` + next + `}}`))
}

// v2UserRecord is one 2.x user record (the prompt text is top-level).
func v2UserRecord(id, text string, created int64) string {
	return fmt.Sprintf(`{"id":%q,"type":"user","text":%s,"time":{"created":%d}}`, id, jsonString(text), created)
}

// v2AssistantRecord is one completed 2.x assistant record carrying the
// given raw content parts.
func v2AssistantRecord(id string, created int64, content ...string) string {
	return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":%d,"completed":%d},"content":[%s],"finish":"stop"}`,
		id, created, created+1, strings.Join(content, ","))
}

// v2TextPart is one 2.x text content part.
func v2TextPart(text string) string {
	return `{"type":"text","text":` + jsonString(text) + `}`
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
