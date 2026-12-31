// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

func gatherAuthLockoutCount(t *testing.T) float64 {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() == "llmsafespaces_auth_lockouts_total" {
			return mf.GetMetric()[0].GetCounter().GetValue()
		}
	}
	return 0
}

// Driving a login into lockout (3 wrong passwords at lockoutAttempts=3)
// must increment llmsafespaces_auth_lockouts_total exactly once: on the
// failed attempt that crosses the threshold. The refused attempts behind
// the lock are not new lockouts.
func TestLogin_LockoutIncrementsAuthLockoutsTotal(t *testing.T) {
	svc, mockDb, mockCache := newLockoutService(t)
	ctx := context.Background()
	const key = "lockout:lockout-metric@e.com"

	hash, _ := bcrypt.GenerateFromPassword([]byte("right"), bcrypt.MinCost)
	user := &types.User{
		ID: "u1", Email: "lockout-metric@e.com", PasswordHash: string(hash), Active: true, EmailVerified: true,
	}
	mockDb.On("GetUserByEmail", ctx, "lockout-metric@e.com").Return(user, nil).Times(3)

	mockCache.On("Get", ctx, key).Return("", errors.New("not found")).Once()
	mockCache.On("Incr", ctx, key, mock.Anything).Return(int64(1), nil).Once()
	mockCache.On("Get", ctx, key).Return("1", nil).Once()
	mockCache.On("Incr", ctx, key, mock.Anything).Return(int64(2), nil).Once()
	mockCache.On("Get", ctx, key).Return("2", nil).Once()
	mockCache.On("Incr", ctx, key, mock.Anything).Return(int64(3), nil).Once()
	mockCache.On("Get", ctx, key).Return("3", nil).Twice()

	before := gatherAuthLockoutCount(t)

	for i := 0; i < 2; i++ {
		_, err := svc.Login(ctx, types.LoginRequest{Email: "lockout-metric@e.com", Password: "wrong"})
		require.Error(t, err)
		assert.Equal(t, before, gatherAuthLockoutCount(t), "attempt %d is below the threshold", i+1)
	}

	_, err := svc.Login(ctx, types.LoginRequest{Email: "lockout-metric@e.com", Password: "wrong"})
	require.Error(t, err)
	assert.Equal(t, before+1, gatherAuthLockoutCount(t), "the threshold-crossing failure is the lockout")

	for i := 0; i < 2; i++ {
		_, err := svc.Login(ctx, types.LoginRequest{Email: "lockout-metric@e.com", Password: "right"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "temporarily locked")
	}
	assert.Equal(t, before+1, gatherAuthLockoutCount(t), "refused attempts behind the lock are not new lockouts")

	mockDb.AssertExpectations(t)
	mockCache.AssertExpectations(t)
}
