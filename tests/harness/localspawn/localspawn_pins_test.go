// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package localspawn

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The mode-resolution pins: the knob wins, the unset default resolves
// on the pod-endpoint envs, and a mis-set value fails LOUD (a silently
// defaulted lane selector would run the wrong lane's legs).
func TestResolveMode_KnobWins(t *testing.T) {
	t.Setenv("TESTSUITE_HARNESS_SPAWN", "local")
	t.Setenv("TESTSUITE_POD_URL", "http://10.0.0.1:4096")
	mode, err := ResolveMode("TESTSUITE", "TESTSUITE_POD_URL")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if mode != ModeLocal {
		t.Fatalf("an explicit local knob must win over a set pod URL: got %q", mode)
	}
	t.Setenv("TESTSUITE_HARNESS_SPAWN", "pod")
	mode, err = ResolveMode("TESTSUITE", "TESTSUITE_POD_URL")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if mode != ModePod {
		t.Fatalf("an explicit pod knob must win: got %q", mode)
	}
}

func TestResolveMode_UnsetResolvesOnThePodURL(t *testing.T) {
	os.Unsetenv("TESTSUITE_HARNESS_SPAWN")
	t.Setenv("TESTSUITE_POD_URL", "http://10.0.0.1:4096")
	mode, err := ResolveMode("TESTSUITE", "TESTSUITE_POD_URL")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if mode != ModePod {
		t.Fatalf("a set pod URL with no knob is the pod lane: got %q", mode)
	}
	os.Unsetenv("TESTSUITE_POD_URL")
	mode, err = ResolveMode("TESTSUITE", "TESTSUITE_POD_URL")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if mode != ModeLocal {
		t.Fatalf("no knob and no pod URL is the LOCAL-SPAWN nightly default: got %q", mode)
	}
}

func TestResolveMode_MissetValueFailsLoud(t *testing.T) {
	t.Setenv("TESTSUITE_HARNESS_SPAWN", "banana")
	_, err := ResolveMode("TESTSUITE")
	if err == nil {
		t.Fatal("a mis-set mode selector must fail loud, never default")
	}
	if !strings.Contains(err.Error(), "banana") || !strings.Contains(err.Error(), "TESTSUITE_HARNESS_SPAWN") {
		t.Fatalf("the refusal must name the knob and the offending value: %v", err)
	}
}

// The credential-gate pin: the missing names are the payload (governance
// rule 5 — a SKIP is never a pass; the skip names EVERY absent var).
func TestMissingCredentials_NamesEveryAbsentVar(t *testing.T) {
	for _, env := range []string{"LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL", "OPENAI_API_BASE", "OPENAI_API_KEY", "OPENAI_DEFAULT_MODEL"} {
		os.Unsetenv(env)
	}
	missing := MissingCredentials()
	if len(missing) != 3 {
		t.Fatalf("all three absent credentials must be named: %v", missing)
	}
	want := map[string]bool{"LLM_BASE_URL": true, "LLM_API_KEY": true, "LLM_MODEL": true}
	for _, m := range missing {
		if !want[m] {
			t.Fatalf("unexpected missing name %q (want exactly the LLM_* pattern's names): %v", m, missing)
		}
	}
	t.Setenv("LLM_BASE_URL", "http://relay.example/v1")
	t.Setenv("LLM_API_KEY", "k")
	t.Setenv("LLM_MODEL", "prov/model")
	if missing := MissingCredentials(); len(missing) != 0 {
		t.Fatalf("a complete credential pattern resolves no missing names: %v", missing)
	}
}

// The OPENAI_* fallbacks resolve (local/test.sh's fallback order — the
// same pattern the tier lanes honor).
func TestCredentialsFromEnv_Fallbacks(t *testing.T) {
	for _, env := range []string{"LLM_BASE_URL", "LLM_API_KEY", "LLM_MODEL", "OPENAI_DEFAULT_MODEL"} {
		os.Unsetenv(env)
	}
	t.Setenv("OPENAI_API_BASE", "http://relay.example/v1")
	t.Setenv("OPENAI_API_KEY", "k")
	creds := CredentialsFromEnv()
	if creds.BaseURL != "http://relay.example/v1" || creds.APIKey != "k" {
		t.Fatalf("the OPENAI_* fallbacks must resolve: %+v", creds)
	}
	if creds.Model != "" {
		t.Fatalf("no model fallback set: %+v", creds)
	}
}

// The stub-relay arms' availability gate must consult resolveBinary's
// resolution order (the r1 review's stubrelay-gate-never-executes-in-ci
// finding): the pinned-cache lane a prior download left behind counts as
// available — a gate that refuses the cache lane skips the arms in
// lanes that provision exactly that way, and the headline real-failure
// coverage never executes. Env and PATH must MISS here for the verdicts
// to be the cache lane's own: OPENCODE_BINARY is emptied, PATH is a
// binary-less dir (LookPath can only miss there), and the cache is
// redirected at a fresh temp dir.
func TestBinaryAvailable_AcceptsThePinnedCacheLane(t *testing.T) {
	t.Setenv("OPENCODE_BINARY", "")
	t.Setenv("PATH", t.TempDir()) // no binaries in it: the PATH lane misses deterministically
	orig := pinnedBinaryCacheDir
	cache := t.TempDir()
	pinnedBinaryCacheDir = func() string { return cache }
	t.Cleanup(func() { pinnedBinaryCacheDir = orig })

	if BinaryAvailable() {
		t.Fatal("a cold cache with no OPENCODE_BINARY and no PATH binary must refuse — the gate is the arms' loud-skip verdict, not an always-yes")
	}
	if err := os.WriteFile(filepath.Join(cache, fmt.Sprintf("opencode-%s", opencodeVersionPin)), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("cache write: %v", err)
	}
	if !BinaryAvailable() {
		t.Fatal("the gate must accept the pinned-cache binary — resolveBinary's own provisioning lane (the cache a prior download leaves behind)")
	}
}
