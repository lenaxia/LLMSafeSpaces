// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// gocache_trim.go — the size bound of the PVC-backed Go build cache.
//
// GOCACHE lives on the workspace PVC ($HOME/.cache/go-build, set by the
// controller's platformBaseEnv). Go's own trim is age-only (5 days), so
// this loop bounds it by SIZE (pkg/gocachetrim: oldest-first down to a
// cap derived from the PVC — min(PVC/5, 8Gi)). It runs in whichever
// agentd process carries GOCACHE in its env: the single-container
// agentd (PID 1 of the workspace container) or the uid-1000 supervisor
// in sidecar mode. The agentd sidecar's env carries no GOCACHE (and
// does not mount /home/sandbox), so there it is a no-op by
// construction.

import (
	"context"
	"os"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/gocachetrim"
)

const (
	goCacheTrimFirstDelay = 2 * time.Minute
	goCacheTrimInterval   = 10 * time.Minute
)

// fsTotalBytes is the size of the filesystem holding path (the PVC).
func fsTotalBytes(path string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return int64(st.Blocks) * int64(st.Bsize) //nolint:gosec // G115: bounded by physical disk size
}

// goCacheTrimPass runs one bounded pass over dir. Returns the result
// (zero when the dir or its filesystem is unavailable).
func goCacheTrimPass(ctx context.Context, dir string, fsTotal func(string) int64) (gocachetrim.Result, error) {
	maxBytes, target := gocachetrim.CapFor(fsTotal(dir))
	if maxBytes <= 0 {
		return gocachetrim.Result{}, nil
	}
	return gocachetrim.Trim(ctx, gocachetrim.Config{
		Dir:         dir,
		MaxBytes:    maxBytes,
		TargetBytes: target,
		MinAge:      gocachetrim.DefaultMinAge,
	})
}

// runGoCacheTrimmer loops until ctx is done. No GOCACHE → returns
// immediately.
func runGoCacheTrimmer(ctx context.Context) {
	dir, ok := os.LookupEnv("GOCACHE")
	if !ok || dir == "" {
		return
	}
	t := time.NewTimer(goCacheTrimFirstDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		res, err := goCacheTrimPass(ctx, dir, fsTotalBytes)
		switch {
		case err != nil:
			log.Warn("gocache trim: pass failed", zap.String("dir", dir), zap.Error(err))
		case res.Removed > 0:
			log.Info("gocache trim: bounded the Go build cache",
				zap.String("dir", dir), zap.Int("removed", res.Removed),
				zap.Int64("bytes_before", res.BytesBefore), zap.Int64("bytes_after", res.BytesAfter))
		}
		t.Reset(goCacheTrimInterval)
	}
}
