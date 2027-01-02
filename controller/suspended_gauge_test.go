// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/lenaxia/llmsafespaces/controller/internal/metrics"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
)

func suspendedGaugeValue(t *testing.T, reg *prometheus.Registry) (float64, bool) {
	t.Helper()
	mfs, err := reg.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() == metrics.WorkspacesSuspendedName {
			require.Len(t, mf.GetMetric(), 1)
			return mf.GetMetric()[0].GetGauge().GetValue(), true
		}
	}
	return 0, false
}

func wsInPhase(name string, phase v1.WorkspacePhase) *v1.Workspace {
	ws := &v1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"}}
	ws.Status.Phase = phase
	return ws
}

func TestWorkspacesSuspendedGauge_CountsSuspendedPhaseAtScrape(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		wsInPhase("a", v1.WorkspacePhaseSuspended),
		wsInPhase("b", v1.WorkspacePhaseSuspended),
		wsInPhase("c", v1.WorkspacePhaseActive),
		wsInPhase("d", v1.WorkspacePhaseSuspending),
	).Build()
	reg := prometheus.NewRegistry()
	require.NoError(t, registerWorkspacesSuspendedGauge(reg, c))

	v, ok := suspendedGaugeValue(t, reg)
	require.True(t, ok)
	assert.Equal(t, 2.0, v)

	// Scrape-time count: a resume is reflected on the next scrape with no
	// transition hook to miss.
	ws := &v1.Workspace{}
	require.NoError(t, c.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "a"}, ws))
	ws.Status.Phase = v1.WorkspacePhaseActive
	require.NoError(t, c.Update(context.Background(), ws))

	v, ok = suspendedGaugeValue(t, reg)
	require.True(t, ok)
	assert.Equal(t, 1.0, v)
}

type failingReader struct{ client.Reader }

func (failingReader) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("cache not synced")
}

func TestWorkspacesSuspendedGauge_ListErrorOmitsSample(t *testing.T) {
	reg := prometheus.NewRegistry()
	require.NoError(t, registerWorkspacesSuspendedGauge(reg, failingReader{}))
	_, ok := suspendedGaugeValue(t, reg)
	assert.False(t, ok, "a failed count must not report a false 0")
}

// main must register the gauge on the controller-runtime registry that
// serves /metrics (not the prometheus default registry).
func TestMain_RegistersWorkspacesSuspendedGauge(t *testing.T) {
	src, err := os.ReadFile("main.go")
	require.NoError(t, err)
	assert.Contains(t, string(src), "setupWorkspaceGauges(mgr, ctrlmetrics.Registry)")
	gauges, err := os.ReadFile("suspended_gauge.go")
	require.NoError(t, err)
	assert.Contains(t, string(gauges), "registerWorkspacesSuspendedGauge(reg, mgr.GetClient())")
}

// The operational dashboard's suspended-workspaces panel must query the
// controller gauge registered above (code dive 2026-12-31: it read an API
// gauge nothing wrote, so it always showed 0).
func TestOperationalDashboard_SuspendedPanelQueriesControllerGauge(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "helm", "dashboards", "operational.json"))
	require.NoError(t, err)
	var dash struct {
		Panels []struct {
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	require.NoError(t, json.Unmarshal(raw, &dash))

	var exprs []string
	for _, p := range dash.Panels {
		if p.Title == "Suspended Workspaces (PVC retained)" {
			for _, tg := range p.Targets {
				exprs = append(exprs, tg.Expr)
			}
		}
	}
	require.Len(t, exprs, 1, "exactly one suspended-workspaces panel target")

	re := regexp.MustCompile(`\b(llmsafespaces_[a-z_]+)\{job=~"__LLMSAFESPACES_CTRL_JOB__"\}`)
	m := re.FindStringSubmatch(exprs[0])
	require.NotNil(t, m, "panel must query a controller-job metric: %s", exprs[0])
	assert.Equal(t, metrics.WorkspacesSuspendedName, m[1])
	assert.True(t, strings.HasPrefix(exprs[0], "max("), "every controller replica reports the fleet count; sum would multiply it")

	reg := prometheus.NewRegistry()
	require.NoError(t, registerWorkspacesSuspendedGauge(reg, fake.NewClientBuilder().WithScheme(scheme).Build()))
	_, ok := suspendedGaugeValue(t, reg)
	assert.True(t, ok, "the dashboard's metric name must be the one the registered collector exports")
}
