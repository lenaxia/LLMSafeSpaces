// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_admission_probe.go — the E fail-open backstop's production
// source (the 2026-12-18 incident): the board engine's pressure gate
// fails OPEN on a missing/stale sample (the reporter's own failure
// direction), and the reporter is exactly what dies first when a pod
// saturates — the incident's gate stayed open while the pod OOM-crash-
// looped. The backstop consults the controller-polled CRD status
// (MemoryUsedBytes/MemoryTotalBytes — out-of-band from the pod's push
// seam, refreshed on the agentd statusz poll cadence): a pod at/over
// the admit ratio defers mints even with a dead reporter.

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/kubernetes"
)

// newBoardCRDMemoryProbe reads the workspace pod's cgroup memory from
// the controller-polled CRD status. Every failure shape (client build,
// CRD read, missing memory fields) returns ok=false — the backstop
// must never close the gate on its own failure (the charter's
// fail-open discipline for the probe itself; the gate only CLOSES on a
// positive, fresh-from-the-controller reading).
func newBoardCRDMemoryProbe(client *kubernetes.Client, namespace string) board.CRDMemoryProbe {
	return func(ctx context.Context, workspaceID string) (usedBytes, totalBytes int64, ok bool) {
		v1client, err := client.LlmsafespacesV1()
		if err != nil {
			return 0, 0, false
		}
		ws, err := v1client.Workspaces(namespace).Get(ctx, workspaceID, metav1.GetOptions{})
		if err != nil || ws == nil {
			return 0, 0, false
		}
		if ws.Status.MemoryTotalBytes <= 0 {
			return 0, 0, false
		}
		return ws.Status.MemoryUsedBytes, ws.Status.MemoryTotalBytes, true
	}
}
