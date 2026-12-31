// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

// setupWorkspaceGauges wires the fleet-level workspace gauges.
//
// WorkspacesRunning is seeded from current cluster state: without this, the
// gauge drifts negative on controller restart because existing Active
// workspaces don't re-trigger the Creating→Active transition that calls
// .Inc(), but Suspend unconditionally calls .Dec().
func setupWorkspaceGauges(mgr ctrl.Manager, reg prometheus.Registerer) error {
	if err := mgr.Add(&workspaceGaugeSeeder{Client: mgr.GetClient()}); err != nil {
		return fmt.Errorf("add workspace gauge seeder: %w", err)
	}
	if err := registerWorkspacesSuspendedGauge(reg, mgr.GetClient()); err != nil {
		return fmt.Errorf("register workspaces suspended gauge: %w", err)
	}
	return nil
}

// registerWorkspacesSuspendedGauge wires llmsafespaces_workspaces_suspended
// to a scrape-time count of Suspended workspaces read through r (the
// manager's cache-backed client in production).
func registerWorkspacesSuspendedGauge(reg prometheus.Registerer, r client.Reader) error {
	return reg.Register(metrics.NewWorkspacesSuspendedCollector(func(ctx context.Context) (int, error) {
		return countSuspendedWorkspaces(ctx, r)
	}))
}

func countSuspendedWorkspaces(ctx context.Context, r client.Reader) (int, error) {
	list := &v1.WorkspaceList{}
	if err := r.List(ctx, list); err != nil {
		return 0, err
	}
	n := 0
	for i := range list.Items {
		if list.Items[i].Status.Phase == v1.WorkspacePhaseSuspended {
			n++
		}
	}
	return n, nil
}
