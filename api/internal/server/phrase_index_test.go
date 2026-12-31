// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"sync"
)

// phraseIndex is the recordingIndex with a REGISTERED phrase per harness
// id — the registry shape the phrase-only output rule (owner decision
// 2026-12-31: full session ids are retired) resolves through: Observe
// (the route-edge/stream scrub's update-only read), ResolveShortID (the
// LRU read) and KnownShortID (the lookup-only leg for generic "id"
// keys). Keys are "workspaceID/harnessID".
type phraseIndex struct {
	*recordingIndex
	pmu     sync.Mutex
	phrases map[string]string
}

func newPhraseIndex(phrases map[string]string) *phraseIndex {
	return &phraseIndex{recordingIndex: newRecordingIndex(), phrases: phrases}
}

func (p *phraseIndex) lookup(workspaceID, sessionID string) string {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	return p.phrases[workspaceID+"/"+sessionID]
}

func (p *phraseIndex) Observe(_ context.Context, workspaceID, sessionID string) string {
	return p.lookup(workspaceID, sessionID)
}

func (p *phraseIndex) ResolveShortID(workspaceID, sessionID string) string {
	return p.lookup(workspaceID, sessionID)
}

func (p *phraseIndex) KnownShortID(_ context.Context, workspaceID, sessionID string) string {
	return p.lookup(workspaceID, sessionID)
}
