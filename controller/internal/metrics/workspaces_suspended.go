// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// WorkspacesSuspendedName is the gauge behind the operational dashboard's
// "Suspended Workspaces (PVC retained)" panel.
const WorkspacesSuspendedName = "llmsafespaces_workspaces_suspended"

const workspacesSuspendedScrapeTimeout = 5 * time.Second

// workspacesSuspendedCollector computes the Suspended-phase workspace count
// at scrape time instead of tracking it with Inc/Dec on phase transitions,
// so it cannot drift across controller restarts or missed transitions.
type workspacesSuspendedCollector struct {
	desc  *prometheus.Desc
	count func(context.Context) (int, error)
}

// NewWorkspacesSuspendedCollector returns a collector exporting
// llmsafespaces_workspaces_suspended from count, called once per scrape.
// A count error omits the sample for that scrape rather than reporting 0.
func NewWorkspacesSuspendedCollector(count func(context.Context) (int, error)) prometheus.Collector {
	return &workspacesSuspendedCollector{
		desc: prometheus.NewDesc(WorkspacesSuspendedName,
			"Workspaces currently in Suspended phase (each retains its PVC)", nil, nil),
		count: count,
	}
}

func (c *workspacesSuspendedCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.desc
}

func (c *workspacesSuspendedCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), workspacesSuspendedScrapeTimeout)
	defer cancel()
	n, err := c.count(ctx)
	if err != nil {
		return
	}
	ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(n))
}
