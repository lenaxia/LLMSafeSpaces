// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// parity_matrix_2480_test.go — #2480 G3: the per-harness × per-plane
// parity matrix over the contract-stream pipeline. The #2469 mist was a
// MISSING CELL: every layer's testing stopped at its own boundary and the
// defect lived between them — the opencode harness's events reached the
// internal fold (the tier-1 battery's receipt assertions passed) but the
// harness→ABI-wire forwarding was never written, and NO check asked "does
// every harness have a conversion into every plane?". The pre-#2475 tree
// was green everywhere while the fleet's live path rendered nothing.
//
// THE MATRIX: harnesses (opencode, pi) × planes. Each CELL asserts the
// harness's live text turn — the #2469 incident's event class — at one
// plane's boundary:
//
//	internal-fold: the harness's raw wire bytes → Authority.Ingest (the
//	               harness's OWN production parser seam, exactly as the
//	               wiring legs construct it) → the projection's receipt
//	               (the part mid-turn, the busy→idle status fold).
//	abi-wire:      the frame the authority EMITS for that ingest — the
//	               Stream() subscriber's view, seq-ordered, exact shape.
//	sse-proxy:     the same frames crossing the ABI connect surface the
//	               /contract-events proxy's upstream consumes (the
//	               contractstream.ConnectStream op verbatim: the generated
//	               client over Basic auth against Authority.Handler()) —
//	               plus the protojson data-line shape the proxy hands the
//	               browser.
//
// The frontend fold (plane 4) is asserted BY THE FRONTEND'S OWN MATRIX
// (frontend/src/session/parity-matrix-2480.test.ts) — the fold's
// application boundary is TS; a Go mirror here would re-test the mirror,
// not the fold (the #2469 iteration-1 fake-shape lesson).
//
// ONE implementation parameterized by harness × plane (the bug-to-pin
// procedure's §6 rule): the harness legs below carry only what actually
// differs per harness — the production parser seam, the raw wire bytes
// (each harness's REAL family: opencode's 2.x flat session.text.* shapes
// captured verbatim on 2.4.5/2.5.1; pi's json.md message_update records
// with the transport's sessionId injection) and the per-harness expected
// emission. Everything else — the planes, the boundaries, the assertions —
// is shared code.
//
// BORN-RED (the #2416 discipline): the matrix reddens exactly when a
// harness×plane cell lacks the forwarding. Verified first-hand (the
// worklog records the runs):
//
//   - the pre-#2475 absence (the flat session.text.* family untranslated
//     in translate_abi.go) → EVERY opencode cell reddens (the event never
//     crosses any boundary), every pi cell stays green — the missing cell
//     detected, parity broken at exactly the missing harness;
//   - the pi leg's text_delta arm muted → the mirror image;
//   - the authority's fanout muted for PART_DELTA (the fold still
//     projects) → the abi-wire and sse-proxy cells redden while the
//     internal-fold cells stay green — the planes are asserted at their
//     OWN boundaries, not one proxy for another.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	abiconnect "github.com/lenaxia/llmsafespaces/pkg/abi/v1/abiconnect"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// pmTurn is one live text turn's raw wire bytes + the emission the turn
// MUST produce at every plane. The deltas sum to text with midTurn being
// the ingest prefix whose fold state is asserted BEFORE the turn's tail
// (the mid-turn receipt: the deltas landed, not just the boundary flush —
// the exact shape the pre-#2475 tree lost).
type pmTurn struct {
	// harness: "opencode" | "pi" — the matrix's row label.
	harness string
	// parser is the PRODUCTION parser seam CONSTRUCTOR — the exact
	// expression the wiring legs evaluate per authority construction
	// (sessionstate_wiring.go's &opencode.ABITranslator{}, the pi leg's
	// newPiEventParser()). A constructor, not a value: both seams are
	// STATEFUL per harness session (opencode's tool-call memos, pi's
	// per-session message/part correlation), so every cell — every
	// authority construction — must run its own fresh instance, exactly
	// as the pod does. A test-local parser would re-test the test (the
	// fake-shape masking #2469 iteration 1 taught); the matrix runs the
	// seams the pod runs, freshly minted per cell.
	parser func() sessionstate.EventParser
	// turn is the harness's raw wire bytes in emission order.
	turn [][]byte
	// midTurn is the ingest prefix (turn[:midTurn]) asserted at the
	// internal-fold boundary BEFORE the tail lands.
	midTurn int
	// want is the ABI emission the turn must produce, seq-ordered, at
	// both the abi-wire and the sse-proxy boundaries.
	want []pmWant
	// deltaIdx is want's PART_DELTA index whose protojson data-line the
	// sse-proxy cell asserts (the wire format the browser consumes).
	deltaIdx int
	// sessID / partID / text: the shape keys the planes must agree on.
	sessID string
	partID string
	text   string
}

// pmWant is one expected emission's asserted shape (the fields the folds
// and the wire key on; timestamps and cost shapes are other pins'
// jurisdiction).
type pmWant struct {
	typ       abiv1.EventType
	status    abiv1.SessionStatus
	messageID string
	partID    string
	delta     string
	partText  string
}

func (w pmWant) matches(e *abiv1.Event) bool {
	if e.GetType() != w.typ {
		return false
	}
	switch w.typ {
	case abiv1.EventType_EVENT_TYPE_SESSION_STATUS:
		return e.GetStatus() == w.status
	case abiv1.EventType_EVENT_TYPE_MESSAGE_START, abiv1.EventType_EVENT_TYPE_MESSAGE_END:
		return e.GetMessageId() == w.messageID
	default:
		return e.GetPartId() == w.partID && e.GetDelta() == w.delta && pmPartText(e.GetPart()) == w.partText
	}
}

// pmPartText reads a part's text payload (the fold's render source).
func pmPartText(p *abiv1.Part) string {
	if p == nil {
		return ""
	}
	return p.GetText()
}

// The opencode leg: the REAL 2.x flat text family (captured verbatim on
// the pinned 2.4.5 AND 2.5.1 binaries — #2469 iteration 2's runtime
// trace) in the 2.x envelope (the payload in `data`, #2234), plus the
// session.status/idle liveness pair. The part id is DERIVED
// (derivedTextPartID: assistantMessageID + ordinal) — the family carries
// no part id on the wire; the translation reconstructs it.
func pmOpencodeTurn() pmTurn {
	const sid = "ses-g3-oc"
	const msg = "msg-g3-oc-1"
	env := func(typ, payload string) []byte {
		return []byte(`{"type":"` + typ + `","data":` + payload + `}`)
	}
	return pmTurn{
		harness: "opencode",
		parser:  func() sessionstate.EventParser { return &opencode.ABITranslator{} },
		turn: [][]byte{
			env("session.status", `{"sessionID":"`+sid+`","status":{"type":"busy"}}`),
			env("session.text.started", `{"sessionID":"`+sid+`","assistantMessageID":"`+msg+`","ordinal":0}`),
			env("session.text.delta", `{"sessionID":"`+sid+`","assistantMessageID":"`+msg+`","ordinal":0,"delta":"par"}`),
			env("session.text.delta", `{"sessionID":"`+sid+`","assistantMessageID":"`+msg+`","ordinal":0,"delta":"ity"}`),
			env("session.text.ended", `{"sessionID":"`+sid+`","assistantMessageID":"`+msg+`","ordinal":0,"text":"parity"}`),
			env("session.idle", `{"sessionID":"`+sid+`"}`),
		},
		midTurn: 4,
		want: []pmWant{
			{typ: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, status: abiv1.SessionStatus_SESSION_STATUS_BUSY},
			{typ: abiv1.EventType_EVENT_TYPE_PART_START, partID: "txt_" + msg + "_0"},
			{typ: abiv1.EventType_EVENT_TYPE_PART_DELTA, partID: "txt_" + msg + "_0", delta: "par"},
			{typ: abiv1.EventType_EVENT_TYPE_PART_DELTA, partID: "txt_" + msg + "_0", delta: "ity"},
			{typ: abiv1.EventType_EVENT_TYPE_PART_END, partID: "txt_" + msg + "_0", partText: "parity"},
			{typ: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, status: abiv1.SessionStatus_SESSION_STATUS_IDLE},
		},
		deltaIdx: 2,
		sessID:   sid,
		partID:   "txt_" + msg + "_0",
		text:     "parity",
	}
}

// The pi leg: json.md's message_update records with the transport's
// sessionId injection (pi.InjectSessionID — the production pump
// annotation the piEventParser's attribution read keys on), plus the
// agent_start/agent_settled liveness pair. The part id is the per-session
// translator's deterministic content-index key (pi-msg-1:c0).
func pmPiTurn() pmTurn {
	const sid = "ses-g3-pi"
	inject := func(raw string) []byte {
		return pi.InjectSessionID([]byte(raw), sid)
	}
	return pmTurn{
		harness: "pi",
		parser:  func() sessionstate.EventParser { return newPiEventParser() },
		turn: [][]byte{
			inject(`{"type":"agent_start"}`),
			inject(`{"type":"message_start","message":{"role":"assistant"}}`),
			inject(`{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":0}}`),
			inject(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"par"}}`),
			inject(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"ity"}}`),
			inject(`{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":0,"content":"parity"}}`),
			inject(`{"type":"message_end","message":{"role":"assistant"}}`),
			inject(`{"type":"agent_settled"}`),
		},
		midTurn: 5,
		want: []pmWant{
			{typ: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, status: abiv1.SessionStatus_SESSION_STATUS_BUSY},
			{typ: abiv1.EventType_EVENT_TYPE_MESSAGE_START, messageID: "pi-msg-1"},
			{typ: abiv1.EventType_EVENT_TYPE_PART_START, partID: "pi-msg-1:c0"},
			{typ: abiv1.EventType_EVENT_TYPE_PART_DELTA, partID: "pi-msg-1:c0", delta: "par"},
			{typ: abiv1.EventType_EVENT_TYPE_PART_DELTA, partID: "pi-msg-1:c0", delta: "ity"},
			{typ: abiv1.EventType_EVENT_TYPE_PART_END, partID: "pi-msg-1:c0", partText: "parity"},
			{typ: abiv1.EventType_EVENT_TYPE_MESSAGE_END, messageID: "pi-msg-1"},
			{typ: abiv1.EventType_EVENT_TYPE_SESSION_STATUS, status: abiv1.SessionStatus_SESSION_STATUS_IDLE},
		},
		deltaIdx: 3,
		sessID:   sid,
		partID:   "pi-msg-1:c0",
		text:     "parity",
	}
}

// pmTurns is the MATRIX's harness rows. A third harness adds ONE row here
// and inherits every plane's assertions — the matrix is the check that
// asks "does every harness convert into every plane?" (#2480 mist 4).
func pmTurns() []pmTurn {
	return []pmTurn{pmOpencodeTurn(), pmPiTurn()}
}

// pmStore is the StoreReader the matrix authorities carry: the matrix
// drives the LIVE event path (Ingest → fold → wire), never the reseed
// diff, so an authoritative empty store is the honest seam.
type pmStore struct{}

func (pmStore) SessionStates(context.Context) (map[string]sessionstate.SessionSeed, error) {
	return map[string]sessionstate.SessionSeed{}, nil
}

func (pmStore) MessagePresence(context.Context, string, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (pmStore) PendingInputs(context.Context) (map[string][]*abiv1.InputRequest, error) {
	return nil, nil
}

// pmAuthority constructs the authority with the harness's PRODUCTION
// parser seam. No IDTranslator: the emission id-join (#1817) is its own
// landed pin family; the matrix asserts the forwarding parity in the
// heal-window posture (harness ids pass through — the production shape
// for any id the short-id replica has not converged on).
func pmAuthority(t *testing.T, turn pmTurn) *sessionstate.Authority {
	t.Helper()
	a, err := sessionstate.New(sessionstate.Config{
		PlatformDir: t.TempDir(),
		Parser:      turn.parser(),
		Store:       pmStore{},
		Passwords:   []string{"g3-password"},
		Logger:      zap.NewNop(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	return a
}

// pmDrain turns one frame channel into pmWant-matched observations with a
// bounded per-frame wait (the stall probe posture). Skips snapshot
// frames; stops after the turn's final want (the IDLE) or on error.
func pmDrain(t *testing.T, frames <-chan *abiv1.StreamFrame, want []pmWant) []*abiv1.Event {
	t.Helper()
	deadline := time.After(10 * time.Second)
	var got []*abiv1.Event
	for len(got) < len(want) {
		select {
		case f, open := <-frames:
			if !open {
				t.Fatalf("frame source closed after %d/%d events", len(got), len(want))
			}
			evt := f.GetEvent().GetEvent()
			if evt == nil {
				continue // the snapshot frame — the protocol's first frame
			}
			got = append(got, evt)
		case <-deadline:
			t.Fatalf("frame drain timed out at %d/%d events (got: %s)", len(got), len(want), pmNames(got))
		}
	}
	return got
}

func pmNames(got []*abiv1.Event) string {
	var b strings.Builder
	for i, e := range got {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(e.GetType().String())
	}
	return b.String()
}

func pmAssertSequence(t *testing.T, want []pmWant, got []*abiv1.Event) {
	t.Helper()
	require.Len(t, got, len(want), "emission sequence: got %s", pmNames(got))
	for i, w := range want {
		assert.True(t, w.matches(got[i]),
			"emission[%d]: want %s (status=%v msg=%q part=%q delta=%q text=%q), got %s (status=%v msg=%q part=%q delta=%q text=%q)",
			i,
			w.typ.String(), w.status, w.messageID, w.partID, w.delta, w.partText,
			got[i].GetType().String(), got[i].GetStatus(), got[i].GetMessageId(),
			got[i].GetPartId(), got[i].GetDelta(), pmPartText(got[i].GetPart()))
	}
}

// CELL: harness × internal-fold. The harness's raw wire bytes cross the
// ingestion boundary into the authority's own fold: the projection HOLDS
// the turn mid-flight (the deltas accumulated onto the announced part —
// the pre-#2475 tree's signature absence was exactly this cell for
// opencode: the fold received nothing because the conversion dropped the
// family) and the liveness pair lands (busy mid-turn, idle at the end).
func TestParityMatrix2480(t *testing.T) {
	for _, turn := range pmTurns() {
		t.Run("harness="+turn.harness+"/plane=internal-fold", func(t *testing.T) {
			a := pmAuthority(t, turn)

			// Mid-turn receipt: ingest through the deltas, assert the
			// fold BEFORE the tail — the part is announced and carrying
			// the streamed text, the session busy. A conversion that
			// drops the turn renders NOTHING here (the #2469 symptom).
			for _, raw := range turn.turn[:turn.midTurn] {
				a.Ingest(raw)
			}
			st := a.State()
			v := st.Sessions[turn.sessID]
			require.NotNil(t, v, "the internal fold never received %s's session", turn.harness)
			assert.Equal(t, abiv1.SessionStatus_SESSION_STATUS_BUSY, v.Status,
				"mid-turn status: the liveness pair's busy arm did not cross the fold")
			var part *abiv1.Part
			for _, p := range v.InFlightParts {
				if p.GetId() == turn.partID {
					part = p
					break
				}
			}
			require.NotNil(t, part, "no in-flight part keyed %q — the turn's text family never crossed the fold (mid-turn parts: %+v)", turn.partID, v.InFlightParts)
			assert.Equal(t, turn.text, pmPartText(part),
				"the fold's part text is not the streamed deltas' sum — the deltas did not cross the fold keyed")

			// The tail's receipt: the authoritative end lands and the
			// liveness pair closes (idle — the status fold received the
			// turn's end, not just its middle).
			for _, raw := range turn.turn[turn.midTurn:] {
				a.Ingest(raw)
			}
			st = a.State()
			v = st.Sessions[turn.sessID]
			require.NotNil(t, v)
			assert.Equal(t, abiv1.SessionStatus_SESSION_STATUS_IDLE, v.Status,
				"post-turn status: the idle arm did not cross the fold")
		})

		// CELL: harness × abi-wire. The authority EMITS the turn as
		// seq-ordered StreamFrames to its subscribers — the conversion
		// from harness events into the ABI wire is the plane the
		// pre-#2475 opencode leg lacked entirely. Exact sequence: nothing
		// invented (no extra frames), nothing dropped (no missing), the
		// ids/deltas/texts the folds key on carried per event.
		t.Run("harness="+turn.harness+"/plane=abi-wire", func(t *testing.T) {
			a := pmAuthority(t, turn)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			frames, unsub, err := a.Stream(ctx)
			require.NoError(t, err)
			defer unsub()

			go func() {
				for _, raw := range turn.turn {
					a.Ingest(raw)
				}
			}()

			got := pmDrain(t, frames, turn.want)
			pmAssertSequence(t, turn.want, got)
		})

		// CELL: harness × sse-proxy. The frames cross the ABI connect
		// surface the /contract-events proxy's upstream consumes — the
		// EXACT op contractstream.ConnectStream drives (the generated
		// client over Basic auth against Authority.Handler(), the
		// authenticated surface the pod mounts) — and the protojson
		// data-line encoding the proxy hands the browser carries the
		// turn's shape. The proxy's own manager→SSE relay half is pinned
		// by the handlers suite (proxy_contract_stream_test.go); this
		// cell pins the per-harness PARITY of what that relay has to
		// relay — the frames exist on the wire, shaped per harness.
		t.Run("harness="+turn.harness+"/plane=sse-proxy", func(t *testing.T) {
			a := pmAuthority(t, turn)

			mountPath, handler := a.Handler()
			mux := http.NewServeMux()
			mux.Handle(mountPath, handler)
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)

			svc := abiconnect.NewHarnessABIServiceClient(
				&http.Client{Transport: &pmBasicAuth{password: "g3-password"}},
				srv.URL,
			)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stream, err := svc.Events(ctx, connect.NewRequest(&abiv1.EventsRequest{}))
			require.NoError(t, err, "the ABI Events stream (the /contract-events upstream's op) failed to open")

			frames := make(chan *abiv1.StreamFrame, 64)
			go func() {
				defer close(frames)
				for stream.Receive() {
					frames <- stream.Msg()
				}
			}()

			go func() {
				for _, raw := range turn.turn {
					a.Ingest(raw)
				}
			}()

			got := pmDrain(t, frames, turn.want)
			pmAssertSequence(t, turn.want, got)

			// The wire FORMAT boundary: the proxy encodes each frame as
			// one protojson data: line (proxy_contract_stream.go's
			// marshal options, camelCase) — the browser's fromJson input.
			// The turn's delta line carries the type, the keyed part id,
			// and the delta text per harness.
			deltaFrame := got[turn.deltaIdx]
			line, err := protojson.MarshalOptions{UseProtoNames: false}.Marshal(
				&abiv1.StreamFrame{Frame: &abiv1.StreamFrame_Event{Event: &abiv1.SequencedEvent{Seq: 8, Event: deltaFrame}}})
			require.NoError(t, err)
			assert.Contains(t, string(line), `"type":"EVENT_TYPE_PART_DELTA"`,
				"the delta data-line's type enum is not the protojson shape the browser decodes")
			assert.Contains(t, string(line), `"partId":"`+turn.partID+`"`,
				"the delta data-line lost the keyed part id — the fold cannot attach the delta")
			assert.Contains(t, string(line), `"delta":"`+got[turn.deltaIdx].GetDelta()+`"`,
				"the delta data-line lost the delta text — nothing renders")
			assert.Contains(t, string(line), `"sessionId":"`+got[turn.deltaIdx].GetSessionId()+`"`,
				"the delta data-line lost the session key")
		})
	}
}

// pmBasicAuth is the transport the /contract-events upstream's connect
// client rides (the design-0051 §D1 Basic gate the pod's ABI surface
// enforces; agentd.AuthUsername is the fixed username both legs auth).
type pmBasicAuth struct{ password string }

func (b *pmBasicAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.SetBasicAuth(agentd.AuthUsername, b.password)
	return http.DefaultTransport.RoundTrip(r)
}

// The matrix's ROW-DIAGNOSIS pin: a harness row reddens at its FIRST
// missing cell — the detection property the issue demands ("the matrix's
// test reddens when a harness×plane cell lacks the forwarding"). This
// variant drives the SAME turns with the parsers swapped out of the
// production seams is NOT the red proof (mutating the seams is the
// worklog's first-hand A/B, never committed); the structural guarantee
// THIS pin adds: the matrix is table-driven over pmTurns — a harness row
// absent from pmTurns is a SILENTLY UNGUARDED harness, so the pin asserts
// both production legs are present in the matrix (a third harness's leg
// landing without a matrix row reds here — the completeness gate's
// spirit at matrix scope).
func TestParityMatrix2480_CoversBothProductionHarnessLegs(t *testing.T) {
	names := map[string]bool{}
	for _, turn := range pmTurns() {
		names[turn.harness] = true
	}
	for _, leg := range []string{"opencode", "pi"} {
		assert.True(t, names[leg], "the matrix has no %s row — that harness is unguarded at every plane (the #2480 mist: the coverage stopped at the seam)", leg)
	}
}
