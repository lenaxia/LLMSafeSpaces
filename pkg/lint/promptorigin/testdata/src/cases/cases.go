// Package cases pins the promptorigin rules one shape at a time.
package cases

import (
	"context"

	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

type Adapter interface {
	Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error)
	SendAsync(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (string, error)
}

type Seam interface {
	SessionSend(ctx context.Context, sessionID, text, model string, images []string) (any, error)
	SessionSendAgent(ctx context.Context, sessionID, text, agentName, dedupeKey string) (any, error)
}

type Prompter interface {
	ResumeTurn(ctx context.Context, sessionID, resumeID, text string) error
}

type Config struct {
	AnswerResumer func(ctx context.Context, sid, resumeID, text string) error
}

func RawLiteral(ctx context.Context, a Adapter) {
	_, _ = a.Send(ctx, "", "", "s", "Continue", session.SendOpts{}) // want `the text passed to Adapter.Send carries no origin`
}

func RawParam(ctx context.Context, a Adapter, text string) {
	_, _ = a.SendAsync(ctx, "", "", "s", text, session.SendOpts{}) // want `the text passed to Adapter.SendAsync carries no origin`
}

func StampedVar(ctx context.Context, a Adapter) error {
	text, err := agentmessage.Stamp("Continue", agentmessage.Envelope{Origin: "user", Component: "c"})
	if err != nil {
		return err
	}
	_, err = a.Send(ctx, "", "", "s", text, session.SendOpts{})
	return err
}

func ReassignedVar(ctx context.Context, s Seam) {
	text, _ := agentmessage.Stamp("x", agentmessage.Envelope{})
	text = text + " suffix"
	_, _ = s.SessionSend(ctx, "s", text, "", nil) // want `the text passed to SeamClient.SessionSend carries no origin|the text passed to Seam.SessionSend carries no origin`
}

func ComposerCall(ctx context.Context, s Seam) {
	_, _ = s.SessionSendAgent(ctx, "s", Wake("tsk-a"), "", "")
}

func ComposerVar(ctx context.Context, p Prompter) {
	text := Wake("tsk-a")
	_ = p.ResumeTurn(ctx, "s", "r", text)
}

func BrokenComposer(ctx context.Context, p Prompter) {
	_ = p.ResumeTurn(ctx, "s", "r", Broken("tsk-a")) // the composer itself is reported at its declaration
}

func Passthrough(ctx context.Context, a Adapter, text string) {
	//lsp:prompt-passthrough the outbox worker forwards the accept-stamped text
	_, _ = a.Send(ctx, "", "", "s", text, session.SendOpts{})
}

func PassthroughNeedsReason(ctx context.Context, a Adapter, text string) {
	//lsp:prompt-passthrough
	_, _ = a.Send(ctx, "", "", "s", text, session.SendOpts{}) // want `carries no origin`
}

func FuncField(ctx context.Context, c Config) {
	_ = c.AnswerResumer(ctx, "s", "r", "the answer") // want `the text passed to AnswerResumer carries no origin`
}

func DirectiveSinkCaller() {
	Deliver("raw") // want `the text passed to Deliver carries no origin`
	Deliver(Wake("x"))
}

func ZeroValueVar(ctx context.Context, a Adapter, halt bool) {
	var text string
	if halt {
		text = Wake("h")
	}
	_, _ = a.Send(ctx, "", "", "s", text, session.SendOpts{}) // want `carries no origin`
}

// Wrapper is itself a sink (Send's shape): forwarding its own text
// parameter is a classified pass-through hop, no annotation needed.
type Wrapper struct{ inner Adapter }

func (w *Wrapper) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	return w.inner.Send(ctx, userID, workspaceID, sessionID, text, opts)
}

func (w *Wrapper) SendAsync(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (string, error) {
	return w.inner.SendAsync(ctx, userID, workspaceID, sessionID, "prefix "+text, opts) // want `carries no origin`
}

// Forward is a directive sink: its own text forwards freely.
//
//lsp:prompt-sink text
func Forward(ctx context.Context, a Adapter, text string) { // want Forward:"promptSink\\(2\\)"
	_, _ = a.Send(ctx, "", "", "s", text, session.SendOpts{})
}

func ForwardCaller(ctx context.Context, a Adapter) {
	Forward(ctx, a, "raw") // want `the text passed to Forward carries no origin`
}

// Wake composes a board wake.
//
//lsp:prompt-composer
func Wake(id string) string { // want Wake:"promptComposer"
	line, _ := agentmessage.SentinelLine(agentmessage.Envelope{Origin: "board_wake", Component: "c"})
	return line + "BOARD WAKE " + id
}

// Broken claims to compose but never stamps.
//
//lsp:prompt-composer
func Broken(id string) string { // want Broken:"promptComposer" `Broken is marked //lsp:prompt-composer but never calls`
	return "BOARD WAKE " + id
}

// Deliver forwards text into a session: its callers are checked.
//
//lsp:prompt-sink text
func Deliver(text string) {} // want Deliver:"promptSink\\(0\\)"

// PiAdapter has #2745's send variants: a renamed send of the adapter
// shape is a sink by shape, and the abort restore is a sink by name.
type PiAdapter interface {
	SendForDelivery(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, int, error)
	Requeue(ctx context.Context, userID, workspaceID, sessionID string, texts []string) error
}

func RenamedSendRaw(ctx context.Context, p PiAdapter) {
	_, _, _ = p.SendForDelivery(ctx, "", "", "s", "Continue", session.SendOpts{}) // want `the text passed to PiAdapter.SendForDelivery carries no origin`
}

func RenamedSendStamped(ctx context.Context, p PiAdapter) {
	text, _ := agentmessage.Stamp("Continue", agentmessage.Envelope{Origin: "user", Component: "c"})
	_, _, _ = p.SendForDelivery(ctx, "", "", "s", text, session.SendOpts{})
}

func RequeueUnmarked(ctx context.Context, p PiAdapter, held []string) {
	_ = p.Requeue(ctx, "", "", "s", held) // want `the text passed to PiAdapter.Requeue carries no origin`
}

func RequeueMarked(ctx context.Context, p PiAdapter, held []string) {
	//lsp:prompt-passthrough the drained originals re-posted verbatim
	_ = p.Requeue(ctx, "", "", "s", held)
}

// ClosureWriter is a package-level func literal: a sink inside it is a
// prompt writer like any other (review r2 — the walk once visited only
// FuncDecl bodies).
var ClosureWriter = func(ctx context.Context, a Adapter) {
	_, _ = a.Send(ctx, "", "", "s", "Continue", session.SendOpts{}) // want `the text passed to Adapter.Send carries no origin`
}

// ClosureStamped stamps inside its own literal scope: clean.
var ClosureStamped = func(ctx context.Context, a Adapter) {
	text, _ := agentmessage.Stamp("Continue", agentmessage.Envelope{Origin: "user", Component: "c"})
	_, _ = a.Send(ctx, "", "", "s", text, session.SendOpts{})
}

// ClosureTable holds a writer in a composite-literal field.
var ClosureTable = struct {
	Fire func(ctx context.Context, a Adapter)
}{
	Fire: func(ctx context.Context, a Adapter) {
		_, _ = a.SendAsync(ctx, "", "", "s", "Continue", session.SendOpts{}) // want `the text passed to Adapter.SendAsync carries no origin`
	},
}
