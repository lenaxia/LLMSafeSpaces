// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package testguard

import (
	"strings"
	"testing"
)

func TestCheckEndpoint(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		allow   string
		wantErr bool
	}{
		{"empty passes", "", "", false},
		{"ipv4 loopback", "http://127.0.0.1:8080", "", false},
		{"ipv4 loopback range", "http://127.5.6.7", "", false},
		{"ipv6 loopback", "http://[::1]:9000/x", "", false},
		{"localhost", "http://LOCALHOST:1", "", false},
		{"cluster svc refused", "http://llmsafespaces-api.llmsafespaces.svc:8080", "", true},
		{"public refused", "https://platform.example.com", "", true},
		{"private ip refused", "http://10.0.0.5", "", true},
		{"localhost lookalike refused", "http://localhost.evil.example", "", true},
		{"unparseable refused", "http://[::1:bad", "", true},
		{"opt-in allows", "https://platform.example.com", "1", false},
		{"opt-in must be exactly 1", "https://platform.example.com", "true", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(AllowLiveEnv, tc.allow)
			err := CheckEndpoint(tc.url)
			if (err != nil) != tc.wantErr {
				t.Fatalf("CheckEndpoint(%q) err=%v, wantErr=%v", tc.url, err, tc.wantErr)
			}
		})
	}
}

func TestCheckEndpoint_ErrorRedactsURL(t *testing.T) {
	t.Setenv(AllowLiveEnv, "")
	err := CheckEndpoint("https://user:secret@platform.example.com/internal/v1/x?token=abc")
	if err == nil {
		t.Fatal("want refusal")
	}
	for _, leak := range []string{"secret", "token=abc", "/internal"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaks %q: %v", leak, err)
		}
	}
	if !strings.Contains(err.Error(), "platform.example.com") || !strings.Contains(err.Error(), AllowLiveEnv) {
		t.Fatalf("error must name the host and the opt-in: %v", err)
	}
}

func TestCheckEndpoint_ProductionBinaryUnaffected(t *testing.T) {
	orig := inTest
	t.Cleanup(func() { inTest = orig })
	inTest = func() bool { return false }
	t.Setenv(AllowLiveEnv, "")
	if err := CheckEndpoint("http://llmsafespaces-api.llmsafespaces.svc:8080"); err != nil {
		t.Fatalf("a non-test binary must never be refused: %v", err)
	}
}
