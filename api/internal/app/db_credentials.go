// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/lenaxia/llmsafespaces/api/internal/config"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database"
	"github.com/lenaxia/llmsafespaces/api/internal/services/database/dbcred"
	"github.com/lenaxia/llmsafespaces/api/internal/services/readinessbeat"
)

// newDBPoolConfig is the pgxpool config for the API's pgx-native pools
// (secrets, board): the shared query tracer, and the dbcred hook that
// reads the password for every new connection from the mounted file
// (2027-01-02 rotation incident) — never from a DSN.
func newDBPoolConfig(cfg *config.Config, log *logger.Logger, pool string) (*pgxpool.Config, error) {
	return dbcred.PoolConfig(cfg, log, database.NewQueryTracer(), dbcred.WithPool(pool))
}

// newReadinessBeat builds the CloudWatch readiness heartbeat (nil when
// the knob is off). It probes this replica's own /readyz — the check the
// kubelet's readiness probe runs.
func newReadinessBeat(cfg *config.Config, log *logger.Logger) (*readinessbeat.Beat, error) {
	hb := cfg.ReadinessHeartbeat
	if !hb.Enabled {
		return nil, nil
	}
	pub, err := readinessbeat.NewCloudWatch(context.Background(), hb.Region, hb.Namespace, hb.Cluster)
	if err != nil {
		return nil, err
	}
	return &readinessbeat.Beat{
		ReadyzURL: fmt.Sprintf("http://127.0.0.1:%d/readyz", cfg.Server.Port),
		Interval:  hb.Interval,
		Publisher: pub,
		Logger:    log,
	}, nil
}
