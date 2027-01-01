// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestError_IsMatchesKindOnly(t *testing.T) {
	cause := errors.New("ThrottlingException: rate exceeded")
	err := NewError(ErrTransient, "codebuild-ecr", "Dispatch", cause)
	if !errors.Is(err, ErrTransient) || !errors.Is(err, cause) {
		t.Fatalf("errors.Is must match the kind and the cause")
	}
	for _, other := range kinds {
		if other != ErrTransient && errors.Is(err, other) {
			t.Fatalf("errors.Is matched unrelated kind %v", other)
		}
	}
	wrapped := fmt.Errorf("start: %w", err)
	if !errors.Is(wrapped, ErrTransient) {
		t.Fatalf("kind lost through fmt wrapping")
	}
	var pe *Error
	if !errors.As(wrapped, &pe) || pe.Provider != "codebuild-ecr" || pe.Op != "Dispatch" {
		t.Fatalf("errors.As = %+v", pe)
	}
}

func TestError_Message(t *testing.T) {
	cases := []struct {
		err  *Error
		want string
	}{
		{NewError(ErrTransient, "p", "Dispatch", errors.New("503")), "p: Dispatch: transient: 503"},
		{NewError(ErrConfig, "codebuild-ecr", "", errors.New("projectName is required")), "codebuild-ecr: invalid config: projectName is required"},
		{NewError(ErrImageNotFound, "", "ResolveImage", nil), "ResolveImage: image not found"},
		{Errorf(ErrIncompleteImage, "", "VerifyMultiArch", "multi-arch contract: missing %s", "linux/arm64"), "VerifyMultiArch: incomplete image: multi-arch contract: missing linux/arm64"},
		{&Error{}, ""},
	}
	for _, tc := range cases {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("Error() = %q, want %q", got, tc.want)
		}
	}
}

func TestError_NilKindMatchesNothing(t *testing.T) {
	if errors.Is(&Error{Err: errors.New("x")}, ErrTransient) {
		t.Fatal("nil Kind matched a sentinel")
	}
}

func TestIsKind(t *testing.T) {
	for _, k := range kinds {
		if !IsKind(k) {
			t.Errorf("IsKind(%v) = false", k)
		}
	}
	if IsKind(errors.New("transient")) || IsKind(ErrUnknownProvider) || IsKind(nil) {
		t.Error("IsKind accepted a non-taxonomy error")
	}
	if len(kinds) != 12 {
		t.Errorf("taxonomy has %d kinds, design §3.3 has 12", len(kinds))
	}
}

func TestKindOf(t *testing.T) {
	for _, k := range kinds {
		wrapped := fmt.Errorf("outer: %w", NewError(k, "p", "Probe", errors.New("cause")))
		if got := KindOf(wrapped); got != k {
			t.Errorf("KindOf(%v) = %v, want %v", wrapped, got, k)
		}
	}
	if KindOf(errors.New("unauthorized")) != nil || KindOf(nil) != nil {
		t.Error("KindOf matched a non-taxonomy error")
	}
}

func TestObservation_Terminal(t *testing.T) {
	for p, want := range map[Phase]bool{
		PhaseQueued: false, PhaseRunning: false, PhaseUnknown: false, "": false,
		PhaseSucceeded: true, PhaseFailed: true, PhaseCancelled: true, PhaseTimedOut: true,
	} {
		if got := (Observation{Phase: p}).Terminal(); got != want {
			t.Errorf("Terminal(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestCompletionMode_Has(t *testing.T) {
	both := CompletionPush | CompletionPoll
	switch {
	case !both.Has(CompletionPush), !both.Has(CompletionPoll), !both.Has(both):
		t.Error("both modes")
	case CompletionPush.Has(CompletionPoll), CompletionPoll.Has(CompletionPush), CompletionPush.Has(both):
		t.Error("single mode claims the other")
	case both.Has(0), CompletionMode(0).Has(CompletionPush):
		t.Error("zero mode")
	}
}

func TestDefaultTagAndTargetString(t *testing.T) {
	k := BuildKey{Hash: "s-0123abcd", BaseVersion: "1.4.0"}
	if got := DefaultTag(k); got != "s-0123abcd-1.4.0" {
		t.Fatalf("DefaultTag = %q", got)
	}
	tg := ImageTarget{Repository: "ghcr.io/lenaxia/llmsafespaces-images/ws", Tag: DefaultTag(k)}
	if got := tg.String(); got != "ghcr.io/lenaxia/llmsafespaces-images/ws:s-0123abcd-1.4.0" {
		t.Fatalf("String = %q", got)
	}
}

func TestTruncateLogTail(t *testing.T) {
	short := "error: E: Unable to locate package foo"
	if got := TruncateLogTail(short); got != short {
		t.Fatalf("short log changed")
	}
	exact := strings.Repeat("x", MaxLogTail)
	if got := TruncateLogTail(exact); got != exact {
		t.Fatalf("log at the cap changed")
	}
	long := strings.Repeat("a", 3*MaxLogTail) + "THE-END"
	got := TruncateLogTail(long)
	if len(got) != MaxLogTail || !strings.HasSuffix(got, "THE-END") {
		t.Fatalf("len=%d suffix ok=%v", len(got), strings.HasSuffix(got, "THE-END"))
	}
	// Multi-byte runes straddling the cut are dropped, never split.
	runes := strings.Repeat("é", MaxLogTail) // 2 bytes each
	got = TruncateLogTail("z" + runes)
	if !utf8.ValidString(got) || len(got) > MaxLogTail || len(got) < MaxLogTail-3 {
		t.Fatalf("invalid or wrongly sized tail: valid=%v len=%d", utf8.ValidString(got), len(got))
	}
}
