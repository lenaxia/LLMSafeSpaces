// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
)

// Image-factory S5: the admin health view's in-flight count and the
// admin build view's list.

func TestCountInFlightBuilds(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(`SELECT count\(\*\) FROM image_factory_builds WHERE status = 'dispatched'`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(4))
	n, err := svc.CountInFlightBuilds(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestCountInFlightBuilds_Error(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WillReturnError(errors.New("boom"))
	_, err := svc.CountInFlightBuilds(context.Background())
	require.ErrorContains(t, err, "count in-flight builds")
}

func TestListRecentBuilds_NewestFirstWithAdminColumns(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	rvJSON := mustJSON(t, imagefactory.ResolvedValues{})
	now := time.Now()
	mock.ExpectQuery(`FROM image_factory_builds\s+ORDER BY started_at DESC, id\s+LIMIT \$1`).
		WithArgs(25).
		WillReturnRows(sqlmock.NewRows(buildColumnsForTest()).
			AddRow("b-2", "cfg-1", "s-hash", "bookworm", "0.6.0", rvJSON,
				"{linux/amd64,linux/arm64}", nil, nil,
				"failed", nil, "tok", "E: boom", "explained", nil, now, now, "platform", nil,
				"codebuild-ecr", "arn:batch:1", "https://console.aws/logs", "build", nil, nil, 0, nil).
			AddRow("b-1", "cfg-1", "s-hash", "bookworm", "0.6.0", rvJSON,
				"{linux/amd64,linux/arm64}", nil, nil,
				"dispatched", nil, "tok", nil, nil, nil, now.Add(-time.Hour), nil, "platform", nil,
				"codebuild-ecr", "arn:batch:0", nil, nil, nil, nil, 0, nil))
	got, err := svc.ListRecentBuilds(context.Background(), 25)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "b-2", got[0].ID)
	assert.Equal(t, "https://console.aws/logs", got[0].LogsURL)
	assert.Equal(t, "build", got[0].FailureClass)
	assert.Equal(t, "codebuild-ecr", got[0].Provider)
	assert.Equal(t, "", got[1].LogsURL)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestListRecentBuilds_Error(t *testing.T) {
	t.Parallel()
	svc, mock := newMockService(t)
	mock.ExpectQuery(qAny).WillReturnError(errors.New("boom"))
	_, err := svc.ListRecentBuilds(context.Background(), 25)
	require.ErrorContains(t, err, "list recent builds")
	require.ErrorContains(t, err, "boom")
}
