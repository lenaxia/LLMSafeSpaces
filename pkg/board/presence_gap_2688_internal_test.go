// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import "testing"

// TestPresenceLineState_2688 pins the presence_channel line's verdict:
// any stale (frozen-claims) channel reads down, else any beating
// channel reads ok, else never_published.
func TestPresenceLineState_2688(t *testing.T) {
	cases := []struct {
		name string
		line HealthPresenceChannel
		want string
	}{
		{"one stale", HealthPresenceChannel{Stale: 1}, PresenceStateDown},
		{"stale beside fresh", HealthPresenceChannel{Fresh: 3, Stale: 1, NeverPublished: 1}, PresenceStateDown},
		{"fresh only", HealthPresenceChannel{Fresh: 2}, PresenceStateOK},
		{"fresh beside never published", HealthPresenceChannel{Fresh: 1, NeverPublished: 2}, PresenceStateOK},
		{"never published only", HealthPresenceChannel{NeverPublished: 1}, PresenceStateNeverPublished},
	}
	for _, tc := range cases {
		if got := presenceLineState(&tc.line); got != tc.want {
			t.Errorf("%s: state = %q, want %q", tc.name, got, tc.want)
		}
	}
}
