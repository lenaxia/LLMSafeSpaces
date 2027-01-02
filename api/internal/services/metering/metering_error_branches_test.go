// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package metering

// Coverage audit S11 (gap 10; test-audit/01-matrix.md §3.2-19): metering.go
// had 38 error branches and 8 of them were reached by -short tests (21%).
// Each test below drives one store failure and pins what the caller sees:
// a wrapped error naming the step (so an operator can tell a read failure
// from a commit failure), and, for the quota paths, the allow/deny value
// the proxy gate acts on. ReserveQuota fails closed (#768b). CheckQuota
// returns its error to the proxy, which turns it into quotaCheckFailed.

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	testifymock "github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/mocks"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/pkg/billing"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

var (
	errDB    = errors.New("db: connection reset")
	errOwner = types.BillingOwner{ID: "user-1", Type: types.OwnerTypeUser}
)

func requireWrapped(t *testing.T, err error, step string) {
	t.Helper()
	require.Error(t, err)
	assert.ErrorIs(t, err, errDB, "the store error must stay unwrappable")
	assert.Contains(t, err.Error(), step, "the error must name the failing step")
}

// --- GetUsage / GetUsageByWorkspace ------------------------------------

func TestGetUsage_ErrorBranches(t *testing.T) {
	from, to := time.Now().Add(-time.Hour), time.Now()
	cases := []struct {
		name  string
		setup func(sqlmock.Sqlmock)
		step  string
	}{
		{"query fails", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events").WillReturnError(errDB)
		}, "query usage"},
		{"scan fails", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events").WillReturnRows(
				sqlmock.NewRows([]string{"event_type", "workspace_id", "day", "sum"}).
					AddRow("llm_tokens", "ws-1", time.Now(), int64(1)).RowError(0, errDB))
		}, "rows iteration error"},
		{"bad column type", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events").WillReturnRows(
				sqlmock.NewRows([]string{"event_type", "workspace_id", "day", "sum"}).
					AddRow("llm_tokens", "ws-1", "not-a-time", int64(1)))
		}, "scan usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mock, cleanup := setupTestService(t)
			defer cleanup()
			tc.setup(mock)
			report, err := svc.GetUsage(context.Background(), errOwner, from, to)
			assert.Nil(t, report, "a failed read must not return a partial report")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.step)
			if tc.name != "bad column type" {
				assert.ErrorIs(t, err, errDB)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestGetUsageByWorkspace_ErrorBranches(t *testing.T) {
	from, to := time.Now().Add(-time.Hour), time.Now()
	cases := []struct {
		name  string
		setup func(sqlmock.Sqlmock)
		step  string
		isDB  bool
	}{
		{"query fails", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events").WillReturnError(errDB)
		}, "query workspace usage", true},
		{"row error", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events").WillReturnRows(
				sqlmock.NewRows([]string{"event_type", "day", "sum"}).
					AddRow("llm_tokens", time.Now(), int64(1)).RowError(0, errDB))
		}, "rows iteration error", true},
		{"bad column type", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events").WillReturnRows(
				sqlmock.NewRows([]string{"event_type", "day", "sum"}).
					AddRow("llm_tokens", "not-a-time", int64(1)))
		}, "scan workspace usage", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mock, cleanup := setupTestService(t)
			defer cleanup()
			tc.setup(mock)
			report, err := svc.GetUsageByWorkspace(context.Background(), errOwner, "ws-1", from, to)
			assert.Nil(t, report)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.step)
			if tc.isDB {
				assert.ErrorIs(t, err, errDB)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// --- GetQuotaStatus / CheckQuota ---------------------------------------

func TestGetQuotaStatus_ErrorBranches(t *testing.T) {
	limitCols := []string{"event_type", "period_type", "max_quantity"}
	cases := []struct {
		name  string
		setup func(sqlmock.Sqlmock)
		step  string
		isDB  bool
	}{
		{"limits query fails", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_limits").WillReturnError(errDB)
		}, "query quota limits", true},
		{"limit row scan fails", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_limits").WillReturnRows(
				sqlmock.NewRows(limitCols).AddRow("llm_tokens", "daily", "lots"))
		}, "scan quota limit", false},
		{"usage sum fails", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_limits").WillReturnRows(
				sqlmock.NewRows(limitCols).AddRow("llm_tokens", "daily", int64(100)))
			m.ExpectQuery("SELECT COALESCE\\(SUM\\(quantity\\), 0\\) FROM usage_events").WillReturnError(errDB)
		}, "query quota usage", true},
		{"limits row error", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_limits").WillReturnRows(
				sqlmock.NewRows(limitCols).AddRow("llm_tokens", "daily", int64(100)).RowError(0, errDB))
		}, "rows iteration error", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mock, cleanup := setupTestService(t)
			defer cleanup()
			tc.setup(mock)
			statuses, err := svc.GetQuotaStatus(context.Background(), errOwner)
			assert.Nil(t, statuses, "a failed read must not return partial quota statuses")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.step)
			if tc.isDB {
				assert.ErrorIs(t, err, errDB)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestCheckQuota_ErrorBranches(t *testing.T) {
	t.Run("limit read fails", func(t *testing.T) {
		svc, mock, cleanup := setupTestService(t)
		defer cleanup()
		mock.ExpectQuery("FROM usage_limits").WillReturnError(errDB)
		_, remaining, err := svc.CheckQuota(context.Background(), errOwner, "llm_tokens")
		requireWrapped(t, err, "check quota")
		assert.Zero(t, remaining)
		require.NoError(t, mock.ExpectationsWereMet())
	})
	t.Run("usage sum fails", func(t *testing.T) {
		svc, mock, cleanup := setupTestService(t)
		defer cleanup()
		mock.ExpectQuery("FROM usage_limits").WillReturnRows(
			sqlmock.NewRows([]string{"max_quantity", "period_type"}).AddRow(int64(100), "monthly"))
		mock.ExpectQuery("SELECT COALESCE\\(SUM\\(quantity\\), 0\\) FROM usage_events").WillReturnError(errDB)
		_, remaining, err := svc.CheckQuota(context.Background(), errOwner, "llm_tokens")
		requireWrapped(t, err, "check quota: query quota usage")
		assert.Zero(t, remaining)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// --- ReserveQuota: every step of the locked check-then-insert fails closed

func TestReserveQuota_ErrorBranchesFailClosed(t *testing.T) {
	limitRow := func(m sqlmock.Sqlmock) {
		m.ExpectQuery("FROM usage_limits").WillReturnRows(
			sqlmock.NewRows([]string{"max_quantity", "period_type"}).AddRow(int64(100), "lifetime"))
	}
	lock := func(m sqlmock.Sqlmock) {
		m.ExpectExec("pg_advisory_xact_lock").WillReturnResult(sqlmock.NewResult(0, 1))
	}
	usage := func(m sqlmock.Sqlmock) {
		m.ExpectQuery("SELECT COALESCE\\(SUM\\(quantity\\), 0\\) FROM usage_events").
			WillReturnRows(sqlmock.NewRows([]string{"sum"}).AddRow(int64(10)))
	}
	reserved := func(m sqlmock.Sqlmock) {
		m.ExpectQuery("FROM usage_quota_reservations").
			WillReturnRows(sqlmock.NewRows([]string{"sum"}).AddRow(int64(0)))
	}
	cases := []struct {
		name  string
		setup func(sqlmock.Sqlmock)
		step  string
	}{
		{"begin fails", func(m sqlmock.Sqlmock) {
			limitRow(m)
			m.ExpectBegin().WillReturnError(errDB)
		}, "reserve quota: begin"},
		{"advisory lock fails", func(m sqlmock.Sqlmock) {
			limitRow(m)
			m.ExpectBegin()
			m.ExpectExec("pg_advisory_xact_lock").WillReturnError(errDB)
			m.ExpectRollback()
		}, "reserve quota: lock"},
		{"usage sum fails", func(m sqlmock.Sqlmock) {
			limitRow(m)
			m.ExpectBegin()
			lock(m)
			m.ExpectQuery("SELECT COALESCE\\(SUM\\(quantity\\), 0\\) FROM usage_events").WillReturnError(errDB)
			m.ExpectRollback()
		}, "reserve quota: usage sum"},
		{"reservation sum fails", func(m sqlmock.Sqlmock) {
			limitRow(m)
			m.ExpectBegin()
			lock(m)
			usage(m)
			m.ExpectQuery("FROM usage_quota_reservations").WillReturnError(errDB)
			m.ExpectRollback()
		}, "reserve quota: reservation sum"},
		{"insert fails", func(m sqlmock.Sqlmock) {
			limitRow(m)
			m.ExpectBegin()
			lock(m)
			usage(m)
			reserved(m)
			m.ExpectExec("INSERT INTO usage_quota_reservations").WillReturnError(errDB)
			m.ExpectRollback()
		}, "reserve quota: insert"},
		{"commit fails", func(m sqlmock.Sqlmock) {
			limitRow(m)
			m.ExpectBegin()
			lock(m)
			usage(m)
			reserved(m)
			m.ExpectExec("INSERT INTO usage_quota_reservations").WillReturnResult(sqlmock.NewResult(1, 1))
			m.ExpectCommit().WillReturnError(errDB)
		}, "reserve quota: commit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mock, cleanup := setupTestService(t)
			defer cleanup()
			tc.setup(mock)
			allowed, remaining, err := svc.ReserveQuota(context.Background(), errOwner, "llm_request", 1)
			requireWrapped(t, err, tc.step)
			assert.False(t, allowed, "a reservation that cannot be recorded must be denied (fail closed, #768b)")
			assert.Zero(t, remaining)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestReapExpiredReservations_Error(t *testing.T) {
	svc, mock, cleanup := setupTestService(t)
	defer cleanup()
	mock.ExpectExec("DELETE FROM usage_quota_reservations").WillReturnError(errDB)
	requireWrapped(t, svc.reapExpiredReservations(context.Background()), "reap expired quota reservations")
	require.NoError(t, mock.ExpectationsWereMet())
}

// --- ExportUsage / exportToStripe: a failure never advances the cursor ---

func TestExportUsage_CursorReadFails(t *testing.T) {
	svc, mock, cleanup := setupTestService(t)
	defer cleanup()
	mock.ExpectQuery("FROM billing_export_cursor").WillReturnError(errDB)
	n, err := svc.ExportUsage(context.Background())
	requireWrapped(t, err, "get export cursor")
	assert.Zero(t, n)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestExportUsage_NoCursorRow_StartsFromZero(t *testing.T) {
	svc, mock, cleanup := setupTestService(t)
	defer cleanup()
	mock.ExpectQuery("FROM billing_export_cursor").WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT COALESCE\\(MAX\\(id\\), 0\\) FROM usage_events").
		WithArgs(int64(0)).WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(int64(3)))
	expectExportCursorUpdate(t, mock, 3)
	n, err := svc.ExportUsage(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestExportUsage_CursorUpdateFails(t *testing.T) {
	svc, mock, cleanup := setupTestService(t)
	defer cleanup()
	expectExportUsageQueries(t, mock, 10, 25, nil)
	mock.ExpectExec("INSERT INTO billing_export_cursor").WithArgs(int64(25)).WillReturnError(errDB)
	n, err := svc.ExportUsage(context.Background())
	requireWrapped(t, err, "update export cursor")
	assert.Zero(t, n, "an unrecorded advance must not report exported events")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestExportUsage_StripeQueryErrors_HoldCursor(t *testing.T) {
	cols := []string{"event_type", "sum", "max_event_time", "external_customer_id"}
	cases := []struct {
		name  string
		setup func(sqlmock.Sqlmock)
		step  string
		isDB  bool
	}{
		{"export query fails", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events ue").WithArgs(int64(10), int64(25)).WillReturnError(errDB)
		}, "query usage events for export", true},
		{"export scan fails", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events ue").WithArgs(int64(10), int64(25)).WillReturnRows(
				sqlmock.NewRows(cols).AddRow("llm_tokens", "many", "2026-06-15T10:00:00Z", "cus_abc"))
		}, "scan usage event for export", false},
		{"export rows error", func(m sqlmock.Sqlmock) {
			m.ExpectQuery("FROM usage_events ue").WithArgs(int64(10), int64(25)).WillReturnRows(
				sqlmock.NewRows(cols).AddRow("llm_tokens", int64(5), "2026-06-15T10:00:00Z", "cus_abc").RowError(0, errDB))
		}, "iterate usage events for export", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, mock, cleanup := setupTestService(t)
			defer cleanup()
			reporter := &fakeUsageReporter{}
			svc.SetUsageReporter(reporter)
			expectExportUsageQueries(t, mock, 10, 25, nil)
			tc.setup(mock)
			// No billing_export_cursor INSERT is expected: sqlmock fails the
			// test if the cursor is advanced past an unreported window.
			n, err := svc.ExportUsage(context.Background())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "cursor held at 10")
			assert.Contains(t, err.Error(), tc.step)
			if tc.isDB {
				assert.ErrorIs(t, err, errDB)
			}
			assert.Zero(t, n)
			assert.Empty(t, reporter.calls, "nothing is reported from a window that could not be read")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// cancelingReporter fails every call and cancels the export's context on
// the first one, so reportWithRetry stops waiting for its next attempt.
type cancelingReporter struct {
	cancel context.CancelFunc
	calls  int
}

func (r *cancelingReporter) ReportUsage(context.Context, []billing.UsageExportEvent) ([]int64, error) {
	r.calls++
	r.cancel()
	return nil, errDB
}

func TestReportWithRetry_ContextCanceledStopsRetrying(t *testing.T) {
	svc, _, cleanup := setupTestService(t)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rpt := &cancelingReporter{cancel: cancel}
	svc.SetUsageReporter(rpt)
	err := svc.reportWithRetry(ctx, []billing.UsageExportEvent{{EventType: "llm_tokens", Quantity: 1, ExternalCustomerID: "cus_a"}})
	requireWrapped(t, err, "report usage to billing provider")
	assert.NotContains(t, err.Error(), "after 3 attempts", "a canceled export stops at once, not after the retry budget")
	assert.Equal(t, 1, rpt.calls)
}

// --- Background loops' error branches ---------------------------------

func TestReapDLQ_QueryFails(t *testing.T) {
	svc, mock, cleanup := setupTestService(t)
	defer cleanup()
	mock.ExpectQuery("FROM usage_events_dlq").WillReturnError(errDB)
	requireWrapped(t, svc.reapDLQ(context.Background()), "query DLQ")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestReconcileComputeTime_OwnerListFails(t *testing.T) {
	svc, mock, cleanup := setupTestService(t)
	defer cleanup()
	dbSvc := new(mocks.MockDatabaseService)
	svc.SetDatabaseService(dbSvc)
	svc.SetActivePhasesChecker(func() map[string]string { return map[string]string{"ws-1": "Active"} })
	dbSvc.On("ListAllWorkspaceOwners", testifymock.Anything).Return(nil, errDB)
	requireWrapped(t, svc.reconcileComputeTime(context.Background()), "list workspace owners")
	dbSvc.AssertExpectations(t)
	require.NoError(t, mock.ExpectationsWereMet(), "no lifecycle query runs without the owner map")
}

type fakeBillingProvider struct {
	records []database.WorkspaceBillingRecord
	err     error
}

func (f *fakeBillingProvider) ListAllWorkspacesForBilling(context.Context) ([]database.WorkspaceBillingRecord, error) {
	return f.records, f.err
}

func TestRecordStorageBytes_ListFails(t *testing.T) {
	svc, _, cleanup := setupTestService(t)
	defer cleanup()
	svc.SetBillingProvider(&fakeBillingProvider{err: errDB})
	requireWrapped(t, svc.recordStorageBytes(context.Background()), "list workspaces for billing")
	assert.Empty(t, svc.ch, "no storage event is recorded when the workspace list fails")
}

func TestRecordStorageBytes_SkipsUnparseableSizes(t *testing.T) {
	svc, _, cleanup := setupTestService(t)
	defer cleanup()
	svc.SetBillingProvider(&fakeBillingProvider{records: []database.WorkspaceBillingRecord{
		{ID: "ws-bad", UserID: "u1", StorageSize: "ten gigs"},
		{ID: "ws-unit", UserID: "u1", StorageSize: "5Zi"},
		{ID: "ws-empty", UserID: "u1", StorageSize: ""},
		{ID: "ws-ok", UserID: "u1", StorageSize: "1Gi"},
	}})
	require.NoError(t, svc.recordStorageBytes(context.Background()))
	require.Len(t, svc.ch, 1, "only the parseable, non-empty size is metered")
	evt := <-svc.ch
	assert.Equal(t, "ws-ok", evt.WorkspaceID)
	assert.Equal(t, int64(1<<30), evt.Quantity)
}

func TestParseStorageSize_Errors(t *testing.T) {
	_, err := parseStorageSize("ten gigs")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unparseable storage size")
	_, err = parseStorageSize("5Zi")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown storage unit "Zi"`)
}
