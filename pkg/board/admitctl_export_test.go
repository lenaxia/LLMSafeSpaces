// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// AdmissionSlotsHeldForTest reports the per-replica HTTP admission
// semaphore's occupancy (design 0082 §4.6) — the constrained-pool pins
// sequence their concurrent admissions on it.
func (s *Service) AdmissionSlotsHeldForTest() int { return len(s.adm.sem) }
