// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package systemnotices injects platform-level system notices into
// agent-bound messages at the Adapter seam (#944).
//
// The disk-pressure nudge was originally implemented inside the proxy's
// raw-transport rewrite, which chat traffic abandoned twice (US-63.7
// moved chat onto the Adapter, #755 moved Send off the V2 queue) — each
// migration silently orphaned the feature. A must-apply-to-every-message
// concern belongs at the ONE seam every entrypoint (HTTP chat, MCP, SDK,
// future triggers) shares: pkg/agent.Adapter. Wrap() decorates that
// seam at its single wiring point (app.go).
package systemnotices

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

// Level is a disk-pressure tier.
type Level string

const (
	LevelNone     Level = "none"
	LevelWarning  Level = "warning"  // >= 90% full
	LevelCritical Level = "critical" // >= 95% full
)

// Default disk-usage ratios at which the notice is injected.
const (
	defaultWarningThreshold  = 0.90
	defaultCriticalThreshold = 0.95
)

// defaultUsageMaxAge is the freshness bound on the CRD's disk mirror
// (#2291). The controller mirrors DiskUsedBytes/DiskTotalBytes from
// agentd /v1/statusz ONLY on successful polls — a poll that stops
// completing (the #2291 class: a pod restart whose admin-token drift
// 401s every scrape) leaves the mirror frozen at its last value
// indefinitely, and the injector previously had no way to know the
// reading was dead. The mirror carries DiskUsedAt, the successful-poll
// timestamp; a reading older than this bound fails-safe to NO notice —
// the same posture as a not-yet-scraped workspace. A stale mirror must
// never nag.
const defaultUsageMaxAge = 10 * time.Minute

// warningThreshold / criticalThreshold are the usage ratios (used/total)
// at which the notice is injected, overridable via environment
// (DISK_WARNING_THRESHOLD / DISK_CRITICAL_THRESHOLD). Values outside
// (0,1) or a collapsed/inverted tier pair (warning >= critical) fall
// back to the defaults so the warning tier is never silently made
// unreachable. Thresholds() serves every in-repo consumer of the
// thresholds (e.g. the uploads disk gate) from this one place; the
// legacy raw-proxy injector that used to read it was deleted with its
// transport path (#828 batch 1) — the noticingAdapter here is the
// sole injector.
var (
	warningThreshold  = envFloatOr("DISK_WARNING_THRESHOLD", defaultWarningThreshold)
	criticalThreshold = envFloatOr("DISK_CRITICAL_THRESHOLD", defaultCriticalThreshold)
	usageMaxAge       = envDurationOr("DISK_NOTICE_MAX_AGE", defaultUsageMaxAge)
)

func init() {
	warningThreshold, criticalThreshold = normalizeThresholds(
		warningThreshold, criticalThreshold, defaultWarningThreshold, defaultCriticalThreshold)
}

// Thresholds returns the active (warning, critical) ratios.
func Thresholds() (float64, float64) {
	return warningThreshold, criticalThreshold
}

func normalizeThresholds(warning, critical, defW, defC float64) (float64, float64) {
	if warning <= 0 || warning >= 1 || critical <= 0 || critical >= 1 || warning >= critical {
		return defW, defC
	}
	return warning, critical
}

func envFloatOr(key string, def float64) float64 {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 && f < 1 {
			return f
		}
	}
	return def
}

// envDurationOr reads a positive duration (Go syntax, e.g. "5m").
// Malformed, zero, or negative values fall back to def so the
// freshness bound can never be disabled by a bad env value.
func envDurationOr(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return def
}

// Ratio computes the used fraction of the workspace disk. Returns 0
// when total is unknown/non-positive so a not-yet-scraped workspace
// never trips the warning (fail-safe).
func Ratio(usedBytes, totalBytes int64) float64 {
	if totalBytes <= 0 {
		return 0
	}
	return float64(usedBytes) / float64(totalBytes)
}

// LevelForRatio maps a usage ratio to a pressure level.
func LevelForRatio(ratio float64) Level {
	switch {
	case ratio >= criticalThreshold:
		return LevelCritical
	case ratio >= warningThreshold:
		return LevelWarning
	default:
		return LevelNone
	}
}

// pctString floors (never rounds) the displayed percentage so it cannot
// cross a level boundary upward: at ratio 0.949999 the level is warning
// (< 0.95) and must display "94%", not "95%".
func pctString(ratio float64) string {
	return fmt.Sprintf("%.0f%%", math.Floor(ratio*100))
}

// Notice builds the system-notice text injected ahead of the user's
// message. The notice is addressed to the agent (it tells the model
// what to do) but reads naturally if it surfaces in the transcript.
//
//   - Warning (>=90%): nudge the user; no deletion authority.
//   - Critical (>=95%): stronger; may delete ONLY easily-replaceable
//     files (build artifacts, caches); logs are the last resort because
//     they cannot be reproduced; user approval required.
//
// Both tiers name `go clean -cache`: the Go build cache lives on the
// workspace PVC ($HOME/.cache/go-build — controller platformBaseEnv),
// so it counts toward this ratio, and clearing it is always safe (only
// rebuild time is lost). Its steady-state size is bounded by agentd's
// GOCACHE trimmer (pkg/gocachetrim); this notice covers the window in
// which the cache is entirely hot.
//
// This function is the single source of the notice text (originally
// the proxy_disk_pressure wording).
func Notice(level Level, ratio float64) string {
	pct := pctString(ratio)
	switch level {
	case LevelCritical:
		return "System notice: your workspace disk is at " + pct +
			" capacity — critically low. Tell the user their disk is nearly full and offer to help clean it up. " +
			"If the user agrees, delete ONLY files that are easily replaceable: build artifacts and true temporary " +
			"files such as caches. The Go build cache is always safe to clear and is the best first step: run " +
			"`go clean -cache` (it only costs rebuild time). Logs are the last resort — they cannot be reproduced once deleted — so prefer " +
			"build artifacts and caches first, and only consider logs if nothing else frees enough space. " +
			"Never delete anything without the user's explicit approval."
	case LevelWarning:
		return "System notice: your workspace disk is at " + pct +
			" capacity. Gently let the user know their disk is getting full and suggest they free up some space " +
			"(for example by removing old or large files, build artifacts, or caches — `go clean -cache` safely clears " +
			"the Go build cache). Do not delete anything yourself."
	default:
		return ""
	}
}

// WorkspaceDiskUsage sources a workspace's disk usage. Implemented at
// the wiring layer over the Workspace CRD status (the same data the
// controller mirrors from agentd /v1/statusz and the frontend renders)
// — no new telemetry.
//
// observedAt is the successful-poll timestamp of the reading (the
// CRD's DiskUsedAt; the zero Time when the workspace has never been
// scraped). The injector bounds the reading by age: one older than the
// max-age bound (default 10m) is treated as dead and never trips the
// notice (#2291) — the controller only mirrors on successful polls,
// so an old stamp means the poll is failing and the number is frozen.
type WorkspaceDiskUsage interface {
	DiskUsage(ctx context.Context, workspaceID string) (usedBytes, totalBytes int64, observedAt time.Time, err error)
}

// Wrap returns an agent.Adapter that prepends the disk-pressure system
// notice to every Send/SendAsync text at or above the warning
// threshold. All other methods delegate untouched. A nil usage source
// disables injection (the decorator becomes a pass-through).
func Wrap(a agent.Adapter, usage WorkspaceDiskUsage) agent.Adapter {
	return &noticingAdapter{Adapter: a, usage: usage}
}

type noticingAdapter struct {
	agent.Adapter
	usage WorkspaceDiskUsage
}

var _ agent.Adapter = (*noticingAdapter)(nil)

// InvalidatePassword forwards the workspace-password invalidation to
// the wrapped adapter. EXPLICIT, not left to the embedded interface:
// agent.Adapter's method set has no InvalidatePassword, so the
// handlers' structural assertion would fail silently through this
// wrapper and the transports' password memo would survive every
// phase-change invalidation — the #1127 lesson ("production adapters
// are wrapped, and seam assertions fail silently through wrappers",
// the same documentation pkg/agent/adapter.go carries for
// CountMessages). With the forward, the assertion lands here and the
// memo dies on the same invalidation path as the wsstate shared cache.
func (n *noticingAdapter) InvalidatePassword(workspaceID string) {
	if inv, ok := n.Adapter.(interface{ InvalidatePassword(workspaceID string) }); ok {
		inv.InvalidatePassword(workspaceID)
	}
}

// Send / SendAsync are the proxy handler's adapter send chokepoint (the
// outbox worker's V1/V2 delivery and the sync sends ride this wrapper;
// the board's sends ride the bare router and log at
// boardResolvingSender.Send instead): each logs the message's envelope
// (origin, component, event_id, outbox_id, queued_at) at info before
// forwarding (tsk-outland-yoke-covers).
func (n *noticingAdapter) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	logSend(ctx, "send", workspaceID, sessionID, text)
	//lsp:prompt-passthrough the wrapper forwards its caller's (already stamped) text; withNotice inserts after the envelope
	return n.Adapter.Send(ctx, userID, workspaceID, sessionID, n.withNotice(ctx, workspaceID, text), opts)
}

func (n *noticingAdapter) SendAsync(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (string, error) {
	logSend(ctx, "send_async", workspaceID, sessionID, text)
	//lsp:prompt-passthrough the wrapper forwards its caller's (already stamped) text; withNotice inserts after the envelope
	return n.Adapter.SendAsync(ctx, userID, workspaceID, sessionID, n.withNotice(ctx, workspaceID, text), opts)
}

// logSend is the send-path info line: the envelope's fields plus the
// target, never the message body.
func logSend(ctx context.Context, op, workspaceID, sessionID, text string) {
	attrs := append([]any{"op", op, "workspace", workspaceID, "session", sessionID}, agentmessage.LogAttrs(text)...)
	slog.InfoContext(ctx, "prompt send", attrs...)
}

// withNotice prepends the notice when the workspace is at/above the
// warning threshold. Fail-open by construction: a usage read error, an
// unknown total, a below-threshold ratio, a STALE reading (older than
// the max-age bound, #2291), or a nil usage source all return the text
// unchanged.
func (n *noticingAdapter) withNotice(ctx context.Context, workspaceID, text string) string {
	if n.usage == nil {
		return text
	}
	used, total, observedAt, err := n.usage.DiskUsage(ctx, workspaceID)
	if err != nil || total <= 0 {
		return text
	}
	if usageIsStale(observedAt) {
		// #2291: the mirror is frozen (the controller's statusz poll is
		// failing). Failing-safe to silence — the same posture as a
		// not-yet-scraped workspace. A dead reading must never nag.
		return text
	}
	level := LevelForRatio(Ratio(used, total))
	notice := Notice(level, Ratio(used, total))
	if notice == "" {
		return text
	}
	return agentmessage.InsertAfterEnvelope(text, notice)
}

// usageIsStale reports whether a disk reading is older than the
// max-age bound (default 10m, env DISK_NOTICE_MAX_AGE). The zero Time
// (never scraped) counts as stale. Fail-safe: stale suppresses the
// notice — the reading cannot be trusted to describe the filesystem
// the user is actually looking at.
func usageIsStale(observedAt time.Time) bool {
	if observedAt.IsZero() {
		return true
	}
	return time.Since(observedAt) >= usageMaxAge
}
