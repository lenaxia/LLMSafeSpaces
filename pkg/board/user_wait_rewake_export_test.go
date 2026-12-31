// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

import (
	"context"
	"time"
)

// UserWaitRewakesForTest runs the reconciler's user-wait re-wake leg
// alone (the external BoardSuite pins drive it without the rest of the
// sweep).
func UserWaitRewakesForTest(ctx context.Context, s *Service) (int, error) {
	return s.userWaitRewakes(ctx)
}

// SetUserWaitRewakeNowForTest pins the leg's window-bucket clock and
// returns the restore.
func SetUserWaitRewakeNowForTest(now func() time.Time) (restore func()) {
	prev := userWaitRewakeNow
	userWaitRewakeNow = now
	return func() { userWaitRewakeNow = prev }
}
