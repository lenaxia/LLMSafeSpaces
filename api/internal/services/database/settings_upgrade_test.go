// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"encoding/json"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// tsk-crimson-tanker-endures: the seed-default upgrade's SQL shape. The
// guard (value = old default AND updated_at = created_at) is what keeps
// an operator's explicit value — every admin PUT is an UPDATE that the
// trigger stamps — out of reach. The real-trigger behavior is pinned
// in api/migrations (integration tag).
func TestUpgradeUntouchedInstanceSetting_GuardedSQL(t *testing.T) {
	svc, mock, cleanup := setupMockDB(t)
	defer cleanup()

	from := json.RawMessage(`["opencode"]`)
	to := json.RawMessage(`["opencode","pi"]`)
	mock.ExpectExec(regexp.QuoteMeta(UpgradeUntouchedInstanceSettingSQL)).
		WithArgs("harness.enabled", from, to).
		WillReturnResult(sqlmock.NewResult(0, 1))
	up, err := svc.UpgradeUntouchedInstanceSetting(context.Background(), "harness.enabled", from, to)
	require.NoError(t, err)
	require.True(t, up)

	mock.ExpectExec(regexp.QuoteMeta(UpgradeUntouchedInstanceSettingSQL)).
		WithArgs("harness.enabled", from, to).
		WillReturnResult(sqlmock.NewResult(0, 0))
	up, err = svc.UpgradeUntouchedInstanceSetting(context.Background(), "harness.enabled", from, to)
	require.NoError(t, err)
	require.False(t, up, "a touched (or different) row is not upgraded")
	require.NoError(t, mock.ExpectationsWereMet())

	require.Contains(t, UpgradeUntouchedInstanceSettingSQL, "updated_at = created_at")
	require.Contains(t, UpgradeUntouchedInstanceSettingSQL, "value = $2::jsonb")
}
