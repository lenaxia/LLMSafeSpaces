package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TurnLifecycle.tla A1 (G1 NoDoubleResume, #2560): a turn that ended
// while the session held an unresolved durable ask is resumed by the
// user's ANSWER (the recovered-answer resume). The #1732 infra-loss
// auto-resume must skip it — otherwise the turn is resumed twice, the
// first time without the answer.
func TestTurnResume_SkipsATurnThatEndedAwaitingInput(t *testing.T) {
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	s.credResolver = &fakeCredentialResolver{failUntil: 0}
	s.awaitingInput = func(sid string) bool { return sid == "ses_a" }
	turnEventFeed(t, s, evUserMsg1732, evCut1732)
	assert.Equal(t, 0, p.count("ses_a"), "a turn awaiting the user's input must never be auto-resumed — the answer resumes it")
}

func TestTurnResume_StillResumesWhenNoAskIsPending(t *testing.T) {
	p := &fakeResumePrompter{}
	s := newTurnResumeSupervisor(p)
	s.credResolver = &fakeCredentialResolver{failUntil: 0}
	s.awaitingInput = func(string) bool { return false }
	turnEventFeed(t, s, evUserMsg1732, evCut1732)
	assert.Equal(t, 1, p.count("ses_a"), "the #1732 infra-loss resume is unchanged for a turn with no pending ask")
}
