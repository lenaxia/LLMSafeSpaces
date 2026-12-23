#!/usr/bin/env python3
"""fake_openai.py — the fixture OpenAI endpoint for the pi fixture-refresh
capture harness (pkg/agent/pi/testdata/REFRESH.md "How to capture"): an
SSE-streaming OpenAI-compatible server producing one text + one tool-call
round, with the 529 fault injection that drives pi's auto-retry and the
compaction summarization-retry family.

Usage (per REFRESH.md):

    python3 fake_openai.py "persisted reply" 0 &      # :18085

argv[1] is the reply text (the persisted reply); argv[2] the initial
variant:

    0 = full turn: text + reasoning + one bash tool-call round, then a
        529 on the post-tool request (auto-retry), then the final text;
    1 = text-only turn (the persisted session-file snapshot turn);
    2 = boom-probe turn: one bash tool-call whose command carries the
        ext-boom marker the harness extension errors on;
    3 = wide-context turn: text-only reply whose final usage crosses the
        auto-compaction threshold (the next compaction check fires).

POST /mode {"mode":N} (or scripts/switchmode.py) switches variants
between capture segments. Summarization requests (pi's compaction call,
detected by the summary prompt) fail once with 529
(summarization_retry_scheduled) then answer with the compaction summary
at the original capture's usage magnitudes (32000/1200).

Usage rides on the stream chunks as OpenAI usage OBJECTS (100/1 early,
111/7 final — the recorded fixture's usage progression, total 101 -> 118).
"""

import json
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

REPLY = sys.argv[1] if len(sys.argv) > 1 else "persisted reply"
STATE = {
    "mode": int(sys.argv[2]) if len(sys.argv) > 2 else 0,
    "chats": 0,
    "summaries": 0,
}
LOCK = threading.Lock()

CID = "chatcmpl-f"
CREATED = 1794554129
SUMMARY = "User asked to remember 42; assistant replied."


def usage_obj(p, c):
    return {"prompt_tokens": p, "completion_tokens": c, "total_tokens": p + c}


def chunk(delta=None, finish=None, usage=None):
    if usage is None:
        u = usage_obj(100, 1)
    elif isinstance(usage, (tuple, list)):
        u = usage_obj(*usage)
    else:
        u = usage
    return {
        "id": CID,
        "object": "chat.completion.chunk",
        "created": CREATED,
        "model": "fixture-model",
        "choices": [{"index": 0, "delta": delta or {}, "finish_reason": finish}],
        "usage": u,
    }


def sse(objs):
    return "".join("data: " + json.dumps(o, separators=(",", ":")) + "\n\n" for o in objs) + "data: [DONE]\n\n"


def finish_block(final_usage):
    out = [chunk(delta={}, finish="stop", usage=final_usage)]
    tail = chunk(delta={}, finish=None, usage=final_usage)
    tail["choices"] = []
    out.append(tail)
    return out


def stream_text(deltas, final_usage=(111, 7)):
    """A text-only completion: role chunk, content deltas, finish stop."""
    out = [chunk(delta={"role": "assistant", "content": ""}, usage=(100, 1))]
    for i, d in enumerate(deltas):
        last = i == len(deltas) - 1
        out.append(chunk(delta={"content": d}, usage=final_usage if last else (100, 1)))
    return out + finish_block(final_usage)


def stream_tool_round(text_deltas, reasoning_deltas, tool_id, tool_name, tool_args):
    """One text + reasoning + tool-call round (finish tool_calls)."""
    out = [chunk(delta={"role": "assistant", "content": ""}, usage=(100, 1))]
    for d in text_deltas:
        out.append(chunk(delta={"content": d}, usage=(100, 1)))
    for i, d in enumerate(reasoning_deltas):
        last = i == len(reasoning_deltas) - 1
        out.append(chunk(delta={"reasoning_content": d}, usage=(111, 7) if last else (100, 1)))
    out.append(chunk(delta={"tool_calls": [{"index": 0, "id": tool_id, "type": "function",
                                           "function": {"name": tool_name, "arguments": ""}}]}, usage=(111, 7)))
    out.append(chunk(delta={"tool_calls": [{"index": 0, "function": {"arguments": json.dumps(tool_args, separators=(",", ":"))}}]}, usage=(111, 7)))
    out.append(chunk(delta={}, finish="tool_calls", usage=(111, 7)))
    return out


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):  # keep the capture stream clean
        pass

    def _send(self, code, body, ctype="text/plain"):
        raw = body.encode() if isinstance(body, str) else body
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def _sse(self, objs):
        raw = sse(objs).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0) or 0)
        raw = self.rfile.read(n) if n else b"{}"
        try:
            body = json.loads(raw or b"{}")
        except Exception:
            body = {}

        if self.path == "/mode":
            with LOCK:
                STATE["mode"] = int(body.get("mode", STATE["mode"]))
                STATE["chats"] = 0
            self._send(200, "ok")
            return

        if self.path != "/v1/chat/completions":
            self._send(404, "not found")
            return

        blob = json.dumps(body).lower()
        is_summary = "summar" in blob
        with LOCK:
            if is_summary:
                # pi's compaction/branch-summary call: fail once (the
                # summarization-retry family), then answer.
                STATE["summaries"] += 1
                first = STATE["summaries"] == 1
            else:
                first = False
                STATE["chats"] += 1
                mode = STATE["mode"]
                nth = STATE["chats"]

        if first:
            self._send(529, "529 overloaded")
            return

        if is_summary:
            # The compaction summary call — report at the original
            # capture's compaction usage magnitudes.
            self._sse(stream_text([SUMMARY], final_usage=(32000, 1200)))
            return

        # Chat turns, per the current variant.
        if mode == 0:
            if nth == 1:
                self._sse(stream_tool_round(
                    text_deltas=["persisted ", "reply"],
                    reasoning_deltas=["considering", " the number"],
                    tool_id="call_bash1", tool_name="bash",
                    tool_args={"command": "ls"}))
            elif nth == 2:
                # The post-tool continuation: one-shot 529 (the
                # auto-retry family), answered on the retry.
                self._send(529, "529 overloaded")
            elif nth == 3:
                # The post-retry continuation round: content above
                # keepRecentTokens (the compaction needs something to
                # summarize) + usage above reserveTokens, so the run's
                # compaction check fires before the run settles.
                body = "".join(
                    "fixture context line %d: remembers the number 42 for the compaction leg.\n" % i
                    for i in range(2000))
                self._sse(stream_text([body], final_usage=(190000, 2000)))
            else:
                self._sse(stream_text(["persisted " + REPLY]))
        elif mode == 1:
            self._sse(stream_text(["persisted ", "reply "]))
        elif mode == 2:
            if nth == 1:
                self._sse(stream_tool_round(
                    text_deltas=[],
                    reasoning_deltas=[],
                    tool_id="call_boom1", tool_name="bash",
                    tool_args={"command": "echo ext-boom"}))
            else:
                self._sse(stream_text(["boom probe complete"]))
        else:  # mode 3 — the wide-context turn: content above
            # keepRecentTokens (the compaction needs something to
            # summarize) + usage above the reserveTokens trigger.
            body = "".join(
                "fixture context line %d: remembers the number 42 for the compaction leg.\n" % i
                for i in range(2000))
            self._sse(stream_text([body], final_usage=(190000, 2000)))


if __name__ == "__main__":
    server = ThreadingHTTPServer(("127.0.0.1", 18085), Handler)
    server.serve_forever()
