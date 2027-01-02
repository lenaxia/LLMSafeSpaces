// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	pkginterfaces "github.com/lenaxia/llmsafespaces/pkg/interfaces"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

type fakeMCPScopePurger struct {
	res   secrets.MCPScopePurgeResult
	err   error
	calls int
}

func (f *fakeMCPScopePurger) PurgeOutOfScopeMCPAutoApply(context.Context) (secrets.MCPScopePurgeResult, error) {
	f.calls++
	return f.res, f.err
}

type fieldLogger struct {
	infos, warns []string
	fields       map[string]any
}

func (l *fieldLogger) record(kv []interface{}) {
	l.fields = map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		if k, ok := kv[i].(string); ok {
			l.fields[k] = kv[i+1]
		}
	}
}
func (l *fieldLogger) Debug(string, ...interface{}) {}
func (l *fieldLogger) Info(msg string, kv ...interface{}) {
	l.infos = append(l.infos, msg)
	l.record(kv)
}
func (l *fieldLogger) Warn(msg string, kv ...interface{}) {
	l.warns = append(l.warns, msg)
	l.record(kv)
}
func (l *fieldLogger) Error(string, error, ...interface{})               {}
func (l *fieldLogger) Fatal(string, error, ...interface{})               {}
func (l *fieldLogger) Sync() error                                       { return nil }
func (l *fieldLogger) With(...interface{}) pkginterfaces.LoggerInterface { return l }

func TestAuditMCPAutoApplyScope_LogsRemovedCounts(t *testing.T) {
	store := &fakeMCPScopePurger{res: secrets.MCPScopePurgeResult{RulesDeleted: 2, BindingsDeleted: 7, RulesNormalized: 1}}
	log := &fieldLogger{}
	auditMCPAutoApplyScope(context.Background(), store, log)
	assert.Equal(t, 1, store.calls)
	assert.Len(t, log.warns, 1, "removals are surfaced at warn level")
	assert.Equal(t, int64(2), log.fields["rulesDeleted"])
	assert.Equal(t, int64(7), log.fields["bindingsDeleted"])
	assert.Equal(t, int64(1), log.fields["rulesNormalized"])
}

func TestAuditMCPAutoApplyScope_CleanIsInfo(t *testing.T) {
	store := &fakeMCPScopePurger{}
	log := &fieldLogger{}
	auditMCPAutoApplyScope(context.Background(), store, log)
	assert.Empty(t, log.warns)
	assert.Len(t, log.infos, 1)
	assert.Equal(t, int64(0), log.fields["rulesDeleted"])
}

func TestAuditMCPAutoApplyScope_ErrorIsBestEffort(t *testing.T) {
	store := &fakeMCPScopePurger{err: errors.New("db down")}
	log := &fieldLogger{}
	assert.NotPanics(t, func() { auditMCPAutoApplyScope(context.Background(), store, log) })
	assert.Len(t, log.warns, 1)
	assert.Equal(t, "db down", log.fields["error"])
}

func TestAuditMCPAutoApplyScope_NilSafe(t *testing.T) {
	assert.NotPanics(t, func() { auditMCPAutoApplyScope(context.Background(), nil, nil) })
	assert.NotPanics(t, func() {
		auditMCPAutoApplyScope(context.Background(), &fakeMCPScopePurger{}, nil)
	})
}
