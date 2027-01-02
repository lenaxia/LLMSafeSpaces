// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// harness_capabilities.go — publishes the controller's harness
// buildability verdicts (HarnessBuildability) to the API (2026-12-27
// 57d76dfa: the API offered pi while this controller could never build
// a pi pod). The verdicts depend only on the controller's startup
// configuration, so one publish per start is enough; a configuration
// change requires a restart, which republishes.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/lenaxia/llmsafespaces/pkg/types"
)

const (
	harnessPublishRetryBase = 5 * time.Second
	harnessPublishRetryMax  = 5 * time.Minute
)

// HarnessCapabilityPublisher is a manager Runnable that writes the
// verdicts into the llmsafespaces-controller-harnesses ConfigMap in each
// target namespace: create-or-update, and no write when the stored
// content already matches. RBAC: configmaps get/update scoped by
// resourceNames + unscoped create in the controller-workspace Role.
type HarnessCapabilityPublisher struct {
	// Client performs the writes (writes are never cached).
	Client client.Client
	// Reader reads uncached: a cached ConfigMap Get would start a
	// namespace-wide ConfigMap informer the RBAC does not grant.
	Reader client.Reader
	// Namespaces are the publish targets (the workspace namespace(s)).
	Namespaces []string
	// Verdicts is the content (WorkspaceReconciler.HarnessBuildability).
	Verdicts map[string]types.HarnessBuildability

	// retryBase/retryMax pace re-attempts for a failed namespace
	// (zero = the package defaults; set by tests).
	retryBase, retryMax time.Duration
}

// NeedLeaderElection returns true: one writer at a time (every replica
// would write the same content; the leader suffices).
func (p *HarnessCapabilityPublisher) NeedLeaderElection() bool { return true }

// Start publishes to every namespace, retrying failed namespaces with a
// capped backoff until all succeed or ctx ends. It never returns an
// error (a Runnable error stops the manager): a missing publish only
// means the API fails open and the controller's PodBuildFailed
// condition surfaces a real refusal.
func (p *HarnessCapabilityPublisher) Start(ctx context.Context) error {
	logger := log.FromContext(ctx).WithName("harness-capabilities")
	data, err := harnessVerdictsJSON(p.Verdicts)
	if err != nil {
		logger.Error(err, "harness capabilities: cannot encode verdicts; not publishing")
		return nil
	}
	base, maxWait := p.retryBase, p.retryMax
	if base <= 0 {
		base = harnessPublishRetryBase
	}
	if maxWait <= 0 {
		maxWait = harnessPublishRetryMax
	}
	pending := append([]string(nil), p.Namespaces...)
	wait := base
	for {
		var failed []string
		for _, ns := range pending {
			if err := p.publish(ctx, ns, data); err != nil {
				logger.Info("harness capabilities: publish failed; will retry", "namespace", ns, "error", err.Error(), "retryIn", wait)
				failed = append(failed, ns)
				continue
			}
			logger.Info("harness capabilities published", "namespace", ns, "verdicts", data)
		}
		if len(failed) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		pending = failed
		wait *= 2
		if wait > maxWait {
			wait = maxWait
		}
	}
}

// harnessVerdictsJSON encodes the verdicts deterministically
// (encoding/json sorts map keys), so the compare-before-write is exact.
func harnessVerdictsJSON(v map[string]types.HarnessBuildability) (string, error) {
	if v == nil {
		v = map[string]types.HarnessBuildability{}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (p *HarnessCapabilityPublisher) publish(ctx context.Context, namespace, data string) error {
	key := k8stypes.NamespacedName{Namespace: namespace, Name: types.HarnessBuildabilityConfigMapName}
	cm := &corev1.ConfigMap{}
	err := p.Reader.Get(ctx, key, cm)
	switch {
	case apierrors.IsNotFound(err):
		cm = &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      types.HarnessBuildabilityConfigMapName,
				Namespace: namespace,
				Labels:    map[string]string{"app.kubernetes.io/component": "controller"},
			},
			Data: map[string]string{types.HarnessBuildabilityConfigMapKey: data},
		}
		if err := p.Client.Create(ctx, cm); err != nil {
			return fmt.Errorf("create %s: %w", key, err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("read %s: %w", key, err)
	}
	if cm.Data[types.HarnessBuildabilityConfigMapKey] == data {
		return nil // unchanged: no write
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data[types.HarnessBuildabilityConfigMapKey] = data
	if err := p.Client.Update(ctx, cm); err != nil {
		return fmt.Errorf("update %s: %w", key, err)
	}
	return nil
}

// HarnessCapabilityNamespaces resolves the publish targets: every
// namespace the controller watches plus the workspace namespace (where
// the API reads), de-duplicated and sorted; fallback when both are
// empty (a cluster-wide controller without --workspace-namespace).
func HarnessCapabilityNamespaces(watched []string, workspaceNamespace, fallback string) []string {
	set := map[string]bool{}
	for _, ns := range watched {
		if ns != "" {
			set[ns] = true
		}
	}
	if workspaceNamespace != "" {
		set[workspaceNamespace] = true
	}
	if len(set) == 0 && fallback != "" {
		set[fallback] = true
	}
	out := make([]string, 0, len(set))
	for ns := range set {
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}
