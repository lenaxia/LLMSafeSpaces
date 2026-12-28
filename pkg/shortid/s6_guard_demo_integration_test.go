// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package shortid

import "testing"

// THROWAWAY (coverage audit S6 AC3 demo, never merged): an integration
// test no CI lane selects. The selection guard must fail on it.
func TestS6GuardDemo_NoLaneSelectsThis(t *testing.T) {}
