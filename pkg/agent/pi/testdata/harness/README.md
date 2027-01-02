# The pi-eval capture harness (checked in)

The tools the 2026-12-23 (1.10.0) refresh used, checked in so the next
bump's refresh does not rebuild them from scratch. REFRESH.md's "How to
capture" is the law; these are its implementation.

| File | Role |
|---|---|
| `fake_openai.py` | the fixture OpenAI endpoint (:18085): SSE streaming, one text + one reasoning + one bash tool-call round, usage snapshots on the chunks, the one-shot 529 fault injection (auto-retry + summarization-retry family), the wide-context turn (threshold auto-compaction). `POST /mode` switches variants between segments. |
| `capture.sh` | the driver, the original capture's two-source shape: process B — the text-only turn (the persisted-file snapshot + the three response envelopes, `ev.b.out`); process A — ONE full-lifecycle run resuming the same session (text + reasoning + bash tool-call round, the tool execution, the one-shot 529 auto-retry, the wide continuation that triggers the run's threshold compaction with the one-shot 529 summary failure, the steer/follow_up/clear_queue surface, the rename, the thinking changes, the RPC bash stream, the extension's append + error — all before the single final `agent_settled`; `ev.out`). Pinned pi in RPC mode over a fifo, session id pinned to the canonical synthetic id, `--thinking off`, the harness extension at `/tmp/ext.ts`, SIGTERM once per process. Run it from a checkout of this directory with the pi release tree at `../pi` (or adjust the paths at the top). |
| `ext.ts` | the harness extension (load with `-e`, copy to `/tmp/ext.ts` so the recorded `extensionPath` matches): appends the `my-extension` custom entry on the first rename (after process B's snapshot, so the snapshot keeps the original five-entry shape) and throws on the tool-call turn's end (the `extension_error` record — pi 1.10.0 surfaces extension errors from generic-event handlers; a throwing `tool_call` handler now propagates into the tool result instead). |
| `switchmode.py` | curl-free variant switch for hosts without curl. |
| `assemble.py` | the redaction/extraction pass: events (non-`response` records, in order), the three response envelopes, the persisted-file snapshot -> `fixture_session.jsonl`; maps ids onto the canonical synthetic sequence (the one the platform tests pin), anchors the snapshot timestamps, trims >2000-char strings, never reorders or subsamples. Writes to `refresh-out/`. |

Build the pinned binary per `runtimes/pi/Dockerfile`'s provenance when the
registry image does not carry the pin yet: release source archive
(sha256-verified against `PI_SOURCE_SHA256`) + bun 1.4.4 +
`./scripts/build-binaries.sh --offline-model-data --platform linux-x64`.
