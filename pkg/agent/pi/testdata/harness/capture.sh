#!/usr/bin/env bash
# capture.sh — the pi-eval RPC-mode capture harness, rebuilt from
# pkg/agent/pi/testdata/REFRESH.md ("How to capture") for the 1.10.0
# fixture refresh. Two pi processes over the fifo, mirroring the
# original capture's two-source shape:
#
#   process B (phase 1)  the text-only turn (fake mode 1) -> the
#                        persisted session-file snapshot (the original
#                        capture's five-entry shape) + the get_state /
#                        get_session_stats / get_entries /
#                        get_available_models envelopes (ev.b.out)
#   process A (phase 2)  ONE full-lifecycle run resuming the same
#                        session (fake mode 0): the text + reasoning +
#                        bash tool-call round, the tool execution, the
#                        one-shot 529 auto-retry, the wide continuation
#                        that triggers the run's threshold compaction
#                        (with the one-shot 529 summary failure -> the
#                        summarization-retry family), the steer /
#                        follow_up / clear_queue surface, the rename,
#                        the thinking changes, the RPC bash stream and
#                        the harness extension's append + error — all
#                        before the single final agent_settled
#                        (ev.out; the fixture event stream)
#   stop                 SIGTERM once per process (rpc.md semantics;
#                        never SIGKILL)
#
# The pi process runs with cwd=run/ (containing only fixture-file) so
# the bash tool's ls yields the recorded listing; the pi tree lives at
# ../pi. capture.log keeps the driver's markers.

set -u
cd "$(dirname "$0")"

EVOUT=ev.out
EVBOUT=ev.b.out
EVIN=ev.in
PIDFILE=pi.pid

rm -rf "$EVOUT" "$EVBOUT" "$EVIN" capture.log pi.pid pi-sessions run snapshot.raw.jsonl
mkdir -p pi-sessions run
touch run/fixture-file

python3 fake_openai.py "persisted reply" 1 &
FAKE=$!
sleep 1

mkfifo "$EVIN"
startpi() { # $1 = stdout file — background pi directly (a command
            # substitution would wait on the inherited pipe)
  ( cd run && exec env PI_CODING_AGENT_DIR=../agent-dir ../pi/pi --mode rpc \
      --session-id aaaabbbb-cccc-dddd-eeee-ffff00001111 \
      --session-dir /workspace/pi-eval/pi-sessions \
      --thinking off \
      -e /tmp/ext.ts \
      < ../ev.in > "../$1" 2>&1 ) &
  PI=$!
  echo "$PI" > pi.pid
}

log() { echo "[capture $(date -u +%H:%M:%S)] $*" >> capture.log; }
send() { printf '%s\n' "$1" >&9; log "send: $1"; }
mode() { python3 switchmode.py "$1" >> capture.log 2>&1; }

startpi "$EVBOUT"
log "process B pid $PI; fake pid $FAKE"
exec 9>"$EVIN"
sleep 6

# --- phase 1: the text-only turn + the command surface -------------------
send '{"id":"p1","type":"prompt","message":"remember the number 42"}'
sleep 5
send '{"id":"g2","type":"get_state"}'
sleep 1
send '{"id":"g4","type":"get_session_stats"}'
sleep 1
send '{"id":"g3","type":"get_entries"}'
sleep 1
send '{"id":"b","type":"get_available_models"}'
sleep 2

SNAP=$(ls -t pi-sessions/*.jsonl | head -1)
cp "$SNAP" snapshot.raw.jsonl
log "snapshot: $SNAP"

kill -TERM "$PI"
sleep 2
log "process B stopped"

# --- phase 2: the full lifecycle run (resumes the session) ---------------
mode 0
startpi "$EVOUT"
log "process A pid $PI"
sleep 6
send '{"id":"p2","type":"prompt","message":"remember the number 42"}'
sleep 1
send '{"id":"s1","type":"steer","message":"stand by for the fixture"}'
sleep 1
send '{"id":"f1","type":"follow_up","message":"report the fixture result"}'
sleep 1
send '{"id":"q1","type":"clear_queue"}'
sleep 1
send '{"id":"n1","type":"set_session_name","name":"fixture session name"}'
sleep 1
send '{"id":"t1","type":"set_thinking_level","level":"high"}'
sleep 1
send '{"id":"t2","type":"set_thinking_level","level":"off"}'
sleep 1
send '{"id":"req-9","type":"bash","command":"ls -la"}'
sleep 14

kill -TERM "$PI"
sleep 2
kill -0 "$PI" 2>/dev/null && log "process A still alive after first SIGTERM"
kill "$FAKE" 2>/dev/null
exec 9>&-
log "done; ev.out $(wc -l < "$EVOUT") lines; ev.b.out $(wc -l < "$EVBOUT") lines"
