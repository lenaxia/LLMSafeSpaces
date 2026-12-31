// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// AdmissionSlotsHeldForTest reports the per-replica HTTP admission
// semaphore's occupancy (design 0082 §4.6) — the constrained-pool pins
// sequence their concurrent admissions on it.
func (s *Service) AdmissionSlotsHeldForTest() int { return len(s.adm.sem) }

// FairShareCensusesForTest reports how many owner censuses the read
// edge's fair_share answer has run (design 0082 S3: once per list call).
func FairShareCensusesForTest() int64 { return fairShareCensuses.Load() }
