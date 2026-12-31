// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// busy_source.go — the ONE busy verdict (tsk-fossil-trinket-cheers).
//
// The 2026-12-30 restart of workspace aacdc929 found three surfaces
// answering "is this session busy?" three ways for the same sessions:
//
//   - MCP session_list served the raw harness rows; on 2.x a reader
//     derives busy from time.busy > time.idle — a DURABLE stamp that a
//     turn killed mid-flight never closes (#2596), so an interrupted
//     session reads busy forever;
//   - MCP session_metadata read the live registry but classified the
//     2.x presence word ("running") as not-busy, so it answered
//     busy:false even for sessions with a live turn;
//   - statusz (the controller's drain and idle-suspend counts) composed
//     tracker ∥ authority ∥ registry floor with no ceiling, so a stale
//     tracker or authority busy mark survived after the harness had no
//     turn running — the drain then waited on a dead turn.
//
// The authority is the harness's live turn registry (V1 GET
// /session/status, 2.x GET /api/session/active presence), classified
// by the lane-6 table (session_status_vocab.go), with the #1574
// pending-ask carve-out folded in: a session the authority proves is
// blocked on a user ask (no streaming, no in-flight parts, no queue)
// is not busy. sessionLiveBusy is that verdict; session_list's per-row
// busy, session_metadata's busy and statusz's rendered status all read
// it. statusz differs only in timing: it reads a TTL-cached registry,
// so tracker evidence strictly NEWER than that read wins in either
// direction (applyRegistryFloorLocked / applyRegistryCeilingLocked).

import (
	"bytes"
	"encoding/json"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// sessionLiveBusy is THE busy verdict for one session: the live
// registry says a turn is in flight, and the authority does not prove
// the session is only waiting on the user. truth may be nil.
func sessionLiveBusy(registry map[string]string, truth map[string]busyVerdict, sessionID string) bool {
	if !sessionStatusSaysBusy(registry[sessionID]) {
		return false
	}
	if v, seen := truth[sessionID]; seen && !v.Busy && v.PendingUserAsk {
		return false
	}
	return true
}

// liveBusyTruthMu + liveBusyTruthFn carry the sessionstate authority's
// busy truth to the MCP surfaces, so their verdict applies the same
// pending-ask carve-out statusz applies. Installed once by the pod
// wiring next to the statusz handler; nil means no authority (registry
// only — the bare statusz behavior too).
var (
	liveBusyTruthMu sync.RWMutex
	liveBusyTruthFn busyTruthFn
)

func setLiveBusyTruth(fn busyTruthFn) {
	liveBusyTruthMu.Lock()
	liveBusyTruthFn = fn
	liveBusyTruthMu.Unlock()
}

// liveBusyTruth returns one authority snapshot (nil when not wired).
func liveBusyTruth() map[string]busyVerdict {
	liveBusyTruthMu.RLock()
	fn := liveBusyTruthFn
	liveBusyTruthMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn()
}

// applyRegistryCeilingLocked is the registry floor's other half: with a
// readable registry, a session rendered busy that the registry does not
// list as live renders idle — unless the tracker saw the turn start
// strictly after the registry read (a turn newer than the cached
// snapshot). The stale tracker mark is settled too, so the tracker's
// own busy consumers (restart and credential-apply deferral) stop
// holding on a turn no process runs. registry nil = unreadable or
// stale past grace: inert, the composition is left as it is.
func applyRegistryCeilingLocked(sessions []agentd.SessionInfo, registry map[string]string, registryFetchedAt time.Time, tracker *sessionStatusTracker, busyTruth busyTruthFn) {
	if registry == nil {
		return
	}
	var truth map[string]busyVerdict
	if busyTruth != nil {
		truth = busyTruth()
	}
	for i := range sessions {
		sid := sessions[i].ID
		if !agentd.SessionStatusIsBusy(sessions[i].Status) {
			continue
		}
		if sessionLiveBusy(registry, truth, sid) {
			continue
		}
		if tracker.observedBusyAfter(sid, registryFetchedAt) {
			continue
		}
		sessions[i].Status = "idle"
		if tracker.get(sid) == agentd.SessionStatusBusy {
			tracker.set(sid, "idle")
		}
	}
}

// annotateSessionListBusy adds the live verdict to every session_list
// row as "busy": true|false. registryOK=false (the registry could not
// be read) stamps "busy_unknown": true instead — never a guess. Both
// raw shapes are handled: V1's bare array and the 2.x {data, cursor}
// envelope. Each row's original bytes are kept and the field is spliced
// before the closing brace (the archived filter's discipline); on any
// parse failure the body passes through unchanged.
func annotateSessionListBusy(body []byte, registry map[string]string, truth map[string]busyVerdict, registryOK bool) []byte {
	annotate := func(rows []byte) ([]byte, bool) {
		var elems []json.RawMessage
		if err := json.Unmarshal(rows, &elems); err != nil || elems == nil {
			return nil, false
		}
		out := make([]byte, 0, len(rows)+len(elems)*len(`,"busy":false`))
		out = append(out, '[')
		for i, e := range elems {
			if i > 0 {
				out = append(out, ',')
			}
			var id struct {
				ID string `json:"id"`
			}
			field := `"busy_unknown":true`
			if registryOK {
				if json.Unmarshal(e, &id) != nil || id.ID == "" {
					out = append(out, e...)
					continue
				}
				field = `"busy":false`
				if sessionLiveBusy(registry, truth, id.ID) {
					field = `"busy":true`
				}
			}
			out = append(out, appendObjectField(e, field)...)
		}
		return append(out, ']'), true
	}

	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if out, ok := annotate(trimmed); ok {
			return out
		}
		return body
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return body
	}
	data, ok := env["data"]
	if !ok {
		return body
	}
	rows, ok := annotate(data)
	if !ok {
		return body
	}
	env["data"] = rows
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(env); err != nil {
		return body
	}
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// appendObjectField splices `field` (a `"key":value` fragment) into one
// raw JSON object before its closing brace. Non-objects pass through.
func appendObjectField(e json.RawMessage, field string) []byte {
	trimmed := bytes.TrimRight(e, " \t\r\n")
	if len(trimmed) == 0 || trimmed[len(trimmed)-1] != '}' {
		return e
	}
	inner := trimmed[:len(trimmed)-1]
	res := make([]byte, 0, len(inner)+len(field)+2)
	res = append(res, inner...)
	if !bytes.Equal(bytes.TrimSpace(inner), []byte("{")) {
		res = append(res, ',')
	}
	res = append(res, field...)
	return append(res, '}')
}
