#!/usr/bin/env python3
"""assemble.py — redaction + extraction for the pi fixture refresh
(REFRESH.md "How to capture", the redaction rules byte-shape-faithful):

- events_stream.jsonl  the non-`response` JSON records of ev.out, in
  order, never subsampled or reordered; ids mapped to the canonical
  synthetic sequence; >2000-char strings trimmed;
- get_*_response.json  the matching `response` records, verbatim apart
  from the same redaction (single-line, the recorded file style);
- fixture_session.jsonl  the persisted snapshot (session-format v3),
  same redaction, timestamps anchored to the original capture's canonical
  values so the pinned entry sequence stays byte-identical where the
  shapes coincide.

Canonical anchors (the original S1-S5 capture, which the platform tests
pin): session id aaaabbbb-… (passed to pi via --session-id); entry ids
51e7c1b1 (model_change) -> 3b7f8033 (thinking_level_change) ->
04b3e191 (system message) -> 4acb1be5 (user message) -> 6cd91035
(assistant message); the first extension custom entry -> ext01; later
entries get fresh b0b-prefixed synthetic ids. The capture used the fake
provider (no live data); ids are synthetic already, so the mapping exists
to keep the canonical sequence stable across captures.
"""

import json
import os
import re
import sys

RUN = os.path.dirname(os.path.abspath(__file__))
EVOUT = os.path.join(RUN, "ev.out")
SNAPSHOT = os.path.join(RUN, "snapshot.raw.jsonl")
OUT = os.path.join(RUN, "refresh-out")

SESSION_ID = "aaaabbbb-cccc-dddd-eeee-ffff00001111"
CANONICAL_ENTRY_IDS = ["51e7c1b1", "3b7f8033", "04b3e191", "4acb1be5", "6cd91035"]
CANONICAL_SESSION_TS = "2026-11-13T07:15:23.825Z"
CANONICAL_FILE_TS = "2026-11-13T07-15-23-825Z"
CANONICAL_ENTRY_TS = ["2026-11-13T07:15:23.867Z", "2026-11-13T07:15:23.867Z",
                      "2026-11-13T07:15:29.539Z", "2026-11-13T07:15:29.539Z",
                      "2026-11-13T07:15:29.575Z"]
CANONICAL_MSG_MS = {"system": 1794554129534, "user": 1794554129533, "assistant": 1794554129556}
CANONICAL_CWD = "/workspace/pi-eval"
CANONICAL_SESSION_FILE = "/workspace/pi-eval/pi-sessions/" + CANONICAL_FILE_TS + "_" + SESSION_ID + ".jsonl"

TRIM_LIMIT = 2000

id_map = {}
synthetic_counter = [0]


def fresh_id():
    synthetic_counter[0] += 1
    return "b0b%05x" << 0 if False else "b0b%05x" % synthetic_counter[0]


def map_id(real):
    if real is None:
        return None
    if real in id_map:
        return id_map[real]
    # Hex-shaped pi ids map through the canonical queue first (the
    # snapshot's prefix), then to fresh synthetic ids.
    mapped = fresh_id()
    id_map[real] = mapped
    return mapped


def trim_strings(obj):
    """Trim any string longer than TRIM_LIMIT (byte-shape-faithful apart
    from environment-specific prompt/listing content, per REFRESH.md)."""
    trimmed = 0
    if isinstance(obj, str):
        if len(obj) > TRIM_LIMIT:
            return obj[:TRIM_LIMIT], 1
        return obj, 0
    if isinstance(obj, list):
        out = []
        for v in obj:
            nv, t = trim_strings(v)
            trimmed += t
            out.append(nv)
        return out, trimmed
    if isinstance(obj, dict):
        out = {}
        for k, v in obj.items():
            nv, t = trim_strings(v)
            trimmed += t
            out[k] = nv
        return out, trimmed
    return obj, trimmed


def compact(obj):
    return json.dumps(obj, separators=(",", ":"), ensure_ascii=False)


def spaced(obj):
    return json.dumps(obj, ensure_ascii=False)


def load_records(path):
    records = []
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                rec = json.loads(line)
            except Exception:
                continue  # stderr noise (the startup warning et al.)
            if isinstance(rec, dict):
                records.append(rec)
    return records


def entry_kind(rec):
    """A stable (type, role) key for canonical-id assignment."""
    if rec.get("type") == "message":
        msg = rec.get("message") or {}
        return "message:" + str(msg.get("role"))
    return str(rec.get("type"))


def canonicalize_snapshot():
    """fixture_session.jsonl: the snapshot, ids mapped onto the canonical
    sequence, entry/message timestamps anchored to the original values."""
    with open(SNAPSHOT, encoding="utf-8") as f:
        lines = [ln.strip() for ln in f if ln.strip()]
    out_lines = []
    canonical_i = 0
    for ln in lines:
        rec = json.loads(ln)
        if rec.get("type") == "session":
            rec["timestamp"] = CANONICAL_SESSION_TS
            if rec.get("cwd"):
                rec["cwd"] = CANONICAL_CWD
            if rec.get("id"):
                rec["id"] = SESSION_ID
            rec, _ = trim_strings(rec)
            out_lines.append(compact(rec))
            continue
        kind = entry_kind(rec)
        real_id = rec.get("id")
        if real_id:
            if kind == "custom" and rec.get("customType") == "my-extension":
                # The original capture's canonical extension-entry id; the
                # entry_appended event record maps through the same entry.
                id_map[real_id] = "ext01"
                rec["id"] = "ext01"
            elif canonical_i < len(CANONICAL_ENTRY_IDS):
                id_map[real_id] = CANONICAL_ENTRY_IDS[canonical_i]
                rec["id"] = CANONICAL_ENTRY_IDS[canonical_i]
            else:
                rec["id"] = map_id(real_id)
            canonical_i += 1
        if "parentId" in rec:
            rec["parentId"] = map_id(rec.get("parentId"))
        # Positional timestamp anchors for the canonical prefix.
        if canonical_i <= len(CANONICAL_ENTRY_TS) and rec.get("type") != "session":
            idx = canonical_i - 1
            if 0 <= idx < len(CANONICAL_ENTRY_TS):
                rec["timestamp"] = CANONICAL_ENTRY_TS[idx]
        if rec.get("type") == "session":
            rec["timestamp"] = CANONICAL_SESSION_TS
            if rec.get("cwd"):
                rec["cwd"] = CANONICAL_CWD
            if rec.get("id"):
                rec["id"] = SESSION_ID
        msg = rec.get("message")
        if isinstance(msg, dict) and canonical_i <= len(CANONICAL_ENTRY_TS):
            role = msg.get("role")
            if role in CANONICAL_MSG_MS and "timestamp" in msg:
                msg["timestamp"] = CANONICAL_MSG_MS[role]
            # The system entry's sections.cwd carries the capture cwd.
            sections = msg.get("sections")
            if isinstance(sections, dict):
                cwd = sections.get("cwd")
                if isinstance(cwd, str):
                    sections["cwd"] = cwd.replace(os.path.join(RUN, "run"), CANONICAL_CWD)
        rec, _ = trim_strings(rec)
        out_lines.append(compact(rec))
    return out_lines


def canonical_file_name(path_value):
    """Rewrite any session-file reference to the canonical path."""
    if not isinstance(path_value, str):
        return path_value
    return re.sub(r"pi-sessions/\d{4}-\d{2}-\d{2}T[\d-]+Z_" + re.escape(SESSION_ID) + r"\.jsonl",
                  "pi-sessions/" + CANONICAL_FILE_TS + "_" + SESSION_ID + ".jsonl", path_value)


def redact_record(rec, entry_owner=False):
    """Map ids (entry.id/parentId/targetId and any 8-hex id-valued field
    the entry_appended family carries) and session-file paths."""
    if rec.get("type") == "entry_appended":
        entry = rec.get("entry")
        if isinstance(entry, dict):
            eid = entry.get("id")
            if entry.get("type") == "custom" and entry.get("customType") == "my-extension":
                # The original capture's canonical extension-entry id.
                mapped = "ext01"
                id_map[eid] = mapped
                entry["id"] = mapped
            else:
                entry["id"] = map_id(eid)
            for key in ("parentId", "targetId"):
                if key in entry:
                    entry[key] = map_id(entry.get(key))
    result = rec.get("result")
    if isinstance(result, dict) and result.get("firstKeptEntryId"):
        result["firstKeptEntryId"] = map_id(result.get("firstKeptEntryId"))
    if "entry" not in rec:
        for key in ("id", "parentId", "targetId"):
            # Standalone records never carry entry ids in the stream; the
            # entry_appended family is handled above.
            pass
    for key in ("sessionFile",):
        if key in rec:
            rec[key] = canonical_file_name(rec[key])
    data = rec.get("data")
    if isinstance(data, dict):
        for key in ("sessionFile", "sessionId"):
            if key in data:
                if key == "sessionFile":
                    data[key] = canonical_file_name(data[key])
                elif data[key] == SESSION_ID:
                    data[key] = SESSION_ID
    return rec


def main():
    os.makedirs(OUT, exist_ok=True)

    # 1. The snapshot first: builds the canonical id map.
    session_lines = canonicalize_snapshot()
    session_path = os.path.join(OUT, "fixture_session.jsonl")
    with open(session_path, "w", encoding="utf-8") as f:
        f.write("\n".join(session_lines) + "\n")

    # 2. The stream: process A's records (non-response, in order, never
    # reordered or subsampled), plus the three recorded envelopes from
    # process B's stream (first occurrence — the snapshot-era state).
    records = load_records(EVOUT)
    envelope_records = load_records(os.path.join(RUN, "ev.b.out"))
    events = []
    envelopes = {}
    for rec in envelope_records:
        if rec.get("type") == "response":
            cmd = rec.get("command")
            if cmd in ("get_state", "get_session_stats", "get_available_models") and cmd not in envelopes:
                envelopes[cmd] = rec
    for rec in records:
        if rec.get("type") == "response":
            continue
        events.append(rec)

    event_lines = []
    total_trim = 0
    for rec in events:
        rec = redact_record(rec)
        rec, t = trim_strings(rec)
        total_trim += t
        event_lines.append(compact(rec))

    with open(os.path.join(OUT, "events_stream.jsonl"), "w", encoding="utf-8") as f:
        f.write("\n".join(event_lines) + "\n")

    names = {"get_state": "get_state_response.json",
             "get_session_stats": "get_session_stats_response.json",
             "get_available_models": "get_available_models_response.json"}
    for cmd, rec in envelopes.items():
        rec = redact_record(rec)
        rec, t = trim_strings(rec)
        total_trim += t
        with open(os.path.join(OUT, names[cmd]), "w", encoding="utf-8") as f:
            f.write(spaced(rec) + "\n")

    # 3. Report.
    types = {}
    for rec in events:
        types[rec.get("type")] = types.get(rec.get("type"), 0) + 1
    print("event types:", json.dumps(types, sort_keys=True))
    print("envelopes:", sorted(envelopes))
    print("trimmed strings:", total_trim)
    print("session lines:", len(session_lines), "event lines:", len(event_lines))


if __name__ == "__main__":
    main()
