// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// sessionstate_presence_tail.go — the boot re-derivation's one-page tail
// readers (sessionstate.PresenceTailReader; tsk-windy-magnet-pearls). Each
// harness's list order and timestamp unit, with the evidence:
//
//   - opencode V1: GET /session/{id}/message?limit=N answers the NEWEST N
//     messages, ascending within the page (pkg/agent/opencode/
//     verifydelivery.go's page contract; older pages ride &before=
//     <X-Next-Cursor>). One request, no cursor. Timestamps are epoch ms
//     (info.time.{created,completed}, the tool part's
//     state.time.{start,end} — testdata/history_1_18_10_flat_tool.json).
//   - opencode 2.x: GET /api/session/{id}/message?limit=N answers the
//     NEWEST N, DESCENDING (the opaque cursor decodes to
//     {"order":"desc"} — testdata/history_2_4_5_store_tool.json; the
//     adapter's v2OpenTurn walks the page newest-first). Timestamps are
//     epoch ms (time.{created,completed}; the tool part's sibling
//     time.{created,ran,completed}). The turn end is its own record
//     ("idle", outcome succeeded|failed|interrupted); a compaction is
//     its own record ("compaction", status completed — the 2026-12-18
//     probe, client_v2.go).
//   - pi: the persisted .jsonl transcript (the F4 file-scan read —
//     never an attach); the platform's translated messages carry parsed
//     times (pi's RFC3339 entry stamps), normalized to ms here. The file
//     is local (no network page to bound): the read is the scan the
//     store reader already does, and only the newest N translate into
//     the tail.
//
// Payload (corner case 14): neither opencode route offers a field
// projection, so the cheapest correct read is the smallest page (N=10)
// decoded into METADATA-ONLY structs (ids, kinds, timestamps, part
// types/status — content is skipped by the decoder, never retained),
// under the same 8 MiB page cap as the evidence walk: a pathological
// page is a READ ERROR (the bounded unknown window + degrade), never an
// unbounded read.
//
// Reads normalize every timestamp through
// sessionstate.NormalizeStoreTimestamp (ms vs s vs RFC3339 — corner
// case 3) and return the tail CHRONOLOGICALLY (a stable sort on the
// message clock, so the in-page position is the same-ms tie-break).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// presenceTailPageCap bounds one tail page's body (the evidence walk's
// own cap).
const presenceTailPageCap = 8 << 20

// SessionPresenceTail is the opencode store reader's tail read — one
// GET of the newest limit messages through the construction-pinned
// generation arm. 404 is the definitive not-found
// (sessionstate.ErrPresenceSessionGone); every other failure errors.
func (r opencodeStoreReader) SessionPresenceTail(ctx context.Context, sessionID string, limit int) (sessionstate.PresenceTail, error) {
	if limit <= 0 {
		limit = sessionstate.PresenceTailLimit
	}
	v2 := r.gen != nil && r.gen.v2(ctx)
	var path string
	if v2 {
		path = (&opencode.DialectV2{}).SessionMessagePath(sessionID) + "?limit=" + strconv.Itoa(limit)
	} else {
		path = "/session/" + sessionID + "/message?limit=" + strconv.Itoa(limit)
	}
	resp, err := r.client.doRequest(ctx, path)
	if err != nil {
		return sessionstate.PresenceTail{}, fmt.Errorf("presence tail GET %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return sessionstate.PresenceTail{}, fmt.Errorf("presence tail GET %s: %w", path, sessionstate.ErrPresenceSessionGone)
	}
	if resp.StatusCode >= 400 {
		return sessionstate.PresenceTail{}, fmt.Errorf("presence tail GET %s: status %d", path, resp.StatusCode)
	}
	body := io.LimitReader(resp.Body, presenceTailPageCap)
	if v2 {
		return decodePresenceTailV2(body)
	}
	return decodePresenceTailV1(body)
}

// tailTimes is a metadata-only time object: every clock field a harness
// writes, raw (the unit normalizes per value).
type tailTimes struct {
	Created   json.RawMessage `json:"created"`
	Completed json.RawMessage `json:"completed"`
	Start     json.RawMessage `json:"start"`
	End       json.RawMessage `json:"end"`
	Ran       json.RawMessage `json:"ran"`
}

// newest is the object's newest normalized clock (0 = none).
func (t *tailTimes) newest() int64 {
	if t == nil {
		return 0
	}
	var out int64
	for _, raw := range []json.RawMessage{t.Created, t.Completed, t.Start, t.End, t.Ran} {
		if ms, ok := sessionstate.NormalizeStoreTimestamp(raw); ok && ms > out {
			out = ms
		}
	}
	return out
}

// completed reports whether the object carries a completion clock.
func (t *tailTimes) completed() bool {
	if t == nil {
		return false
	}
	_, ok := sessionstate.NormalizeStoreTimestamp(t.Completed)
	return ok
}

func toolRunning(status string) bool {
	return status == "pending" || status == "running"
}

// decodePresenceTailV1 decodes the V1 page: a bare array of
// {info:{id,role,type,finish,error,time}, parts:[{type,tool,state:{status,time}}]}.
func decodePresenceTailV1(body io.Reader) (sessionstate.PresenceTail, error) {
	var msgs []struct {
		Info struct {
			ID     string          `json:"id"`
			Role   string          `json:"role"`
			Type   string          `json:"type"`
			Finish string          `json:"finish"`
			Error  json.RawMessage `json:"error"`
			Time   *tailTimes      `json:"time"`
		} `json:"info"`
		Parts []struct {
			Type  string `json:"type"`
			Tool  string `json:"tool"`
			State *struct {
				Status string     `json:"status"`
				Time   *tailTimes `json:"time"`
			} `json:"state"`
			Time *tailTimes `json:"time"`
		} `json:"parts"`
	}
	if err := decodeStrict(body, &msgs); err != nil {
		return sessionstate.PresenceTail{}, fmt.Errorf("presence tail (V1): decode: %w", err)
	}
	out := sessionstate.PresenceTail{}
	type openFacts struct {
		role, finish string
		completed    bool
		errored      bool
		running      bool
	}
	facts := make([]openFacts, 0, len(msgs))
	for _, m := range msgs {
		kind := m.Info.Role
		if m.Info.Type == "compaction" {
			kind = "compaction"
		}
		tm := sessionstate.PresenceTailMessage{ID: m.Info.ID, Kind: kind, AtMs: m.Info.Time.newest()}
		f := openFacts{
			role:      kind,
			finish:    m.Info.Finish,
			completed: m.Info.Time.completed(),
			errored:   len(m.Info.Error) > 0 && string(m.Info.Error) != "null",
		}
		for _, p := range m.Parts {
			if p.Type == "compaction" {
				tm.Kind, f.role = "compaction", "compaction"
			}
			if p.Type != "tool" {
				continue
			}
			tool := sessionstate.PresenceTailTool{Name: p.Tool, AtMs: p.Time.newest()}
			if p.State != nil {
				tool.Running = toolRunning(p.State.Status)
				if ms := p.State.Time.newest(); ms > tool.AtMs {
					tool.AtMs = ms
				}
			}
			if tool.Running {
				f.running = true
			}
			tm.Tools = append(tm.Tools, tool)
		}
		out.Messages = append(out.Messages, tm)
		facts = append(facts, f)
	}
	order := chronological(out.Messages)
	out.Messages = reorder(out.Messages, order)
	if len(order) > 0 {
		// The open-turn verdict over the NEWEST message: a user message
		// with no reply yet (a compaction request included), or an
		// assistant that never completed, holds a running tool, or ended
		// a step on tool-calls (more steps due). An assistant carrying
		// its own error closed its turn.
		f := facts[order[len(order)-1]]
		switch f.role {
		case "user", "compaction":
			out.Open = f.role == "user" || !f.completed
		case "assistant":
			out.Open = !f.errored && (f.running || !f.completed || f.finish == "tool-calls")
		}
	}
	return out, nil
}

// decodePresenceTailV2 decodes the 2.x page: the {data:[…], cursor}
// envelope, records NEWEST-FIRST (the route's desc order).
func decodePresenceTailV2(body io.Reader) (sessionstate.PresenceTail, error) {
	var page struct {
		Data []struct {
			ID      string     `json:"id"`
			Type    string     `json:"type"`
			Status  string     `json:"status"`
			Time    *tailTimes `json:"time"`
			Content []struct {
				Type  string `json:"type"`
				Name  string `json:"name"`
				State *struct {
					Status string     `json:"status"`
					Time   *tailTimes `json:"time"`
				} `json:"state"`
				Time *tailTimes `json:"time"`
			} `json:"content"`
		} `json:"data"`
	}
	if err := decodeStrict(body, &page); err != nil {
		return sessionstate.PresenceTail{}, fmt.Errorf("presence tail (2.x): decode: %w", err)
	}
	out := sessionstate.PresenceTail{}
	// The open-turn verdict, newest-first (the adapter's v2OpenTurn
	// rule): the newest idle record closes the turn; a user, synthetic
	// or assistant record newer than it opens one; compaction/system
	// records are neither (a compaction still running is open).
	verdict := false
	decided := false
	for _, m := range page.Data {
		if !decided {
			switch m.Type {
			case "idle":
				decided = true
			case "user", "synthetic", "assistant":
				verdict, decided = true, true
			case "compaction":
				if m.Status != "" && m.Status != "completed" {
					verdict, decided = true, true
				}
			}
		}
	}
	out.Open = verdict
	for i := len(page.Data) - 1; i >= 0; i-- { // newest-first → chronological
		m := page.Data[i]
		tm := sessionstate.PresenceTailMessage{ID: m.ID, Kind: m.Type, AtMs: m.Time.newest()}
		for _, c := range m.Content {
			if c.Type != "tool" {
				continue
			}
			tool := sessionstate.PresenceTailTool{Name: c.Name, AtMs: c.Time.newest()}
			if c.State != nil {
				tool.Running = toolRunning(c.State.Status)
				if ms := c.State.Time.newest(); ms > tool.AtMs {
					tool.AtMs = ms
				}
			}
			tm.Tools = append(tm.Tools, tool)
		}
		out.Messages = append(out.Messages, tm)
	}
	out.Messages = reorder(out.Messages, chronological(out.Messages))
	return out, nil
}

// chronological returns the indices of msgs stably sorted by message
// clock (a zero clock keeps its page position) — the harness's own
// order is the tie-break.
func chronological(msgs []sessionstate.PresenceTailMessage) []int {
	idx := make([]int, len(msgs))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		x, y := msgs[idx[a]].AtMs, msgs[idx[b]].AtMs
		if x == 0 || y == 0 {
			return false
		}
		return x < y
	})
	return idx
}

func reorder(msgs []sessionstate.PresenceTailMessage, idx []int) []sessionstate.PresenceTailMessage {
	out := make([]sessionstate.PresenceTailMessage, len(idx))
	for i, j := range idx {
		out[i] = msgs[j]
	}
	return out
}

// presenceTailFromMessages maps a translated transcript's newest limit
// messages (pi's file scan) onto the tail. The open-turn verdict: the
// newest message is a user message (no reply yet) or an assistant
// holding a running tool part.
func presenceTailFromMessages(msgs []session.Message, limit int) sessionstate.PresenceTail {
	if limit <= 0 {
		limit = sessionstate.PresenceTailLimit
	}
	if len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	out := sessionstate.PresenceTail{}
	for _, m := range msgs {
		tm := sessionstate.PresenceTailMessage{ID: m.ID, Kind: string(m.Type)}
		if m.CreatedAt != nil {
			tm.AtMs, _ = sessionstate.TimeToStoreMs(*m.CreatedAt)
		}
		for _, p := range m.Parts {
			if p.Type != session.PartTool || p.Tool == nil {
				continue
			}
			tool := sessionstate.PresenceTailTool{
				Name:    p.Tool.Name,
				Running: p.Tool.State.Status == session.ToolStatusPending || p.Tool.State.Status == session.ToolStatusRunning,
			}
			for _, t := range []*time.Time{p.Tool.State.StartedAt, p.Tool.State.CompletedAt} {
				if t != nil {
					if ms, ok := sessionstate.TimeToStoreMs(*t); ok && ms > tool.AtMs {
						tool.AtMs = ms
					}
				}
			}
			tm.Tools = append(tm.Tools, tool)
		}
		out.Messages = append(out.Messages, tm)
	}
	if n := len(out.Messages); n > 0 {
		last := out.Messages[n-1]
		switch last.Kind {
		case string(session.MessageUser):
			out.Open = true
		case string(session.MessageAssistant):
			for _, t := range last.Tools {
				if t.Running {
					out.Open = true
				}
			}
		}
	}
	return out
}
