// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package readinessbeat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nopLogger struct{ warns int }

func (l *nopLogger) Warn(string, ...interface{}) { l.warns++ }
func (l *nopLogger) Info(string, ...interface{}) {}

type capturePub struct {
	got  []Sample
	fail bool
}

func (p *capturePub) Publish(_ context.Context, s Sample) error {
	if p.fail {
		return errors.New("throttled")
	}
	p.got = append(p.got, s)
	return nil
}

// TestBeatMirrorsReadyz: the beat reports exactly what /readyz (the
// kubelet's readiness probe) answers — 200 ready, 503 not ready (the
// incident's shape), unreachable not ready.
func TestBeatMirrorsReadyz(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	pub := &capturePub{}
	var auth uint64
	b := &Beat{ReadyzURL: srv.URL + "/readyz", Publisher: pub, Logger: &nopLogger{}, Client: srv.Client(),
		AuthFailures: func() uint64 { return auth }}

	assert.True(t, b.Once(context.Background()).Ready)
	status.Store(http.StatusServiceUnavailable)
	auth = 3 // three 28P01s since the last beat
	s := b.Once(context.Background())
	assert.False(t, s.Ready)
	assert.EqualValues(t, 3, s.AuthFailures)
	assert.EqualValues(t, 0, b.Once(context.Background()).AuthFailures, "a delta, not a running total")

	srv.Close()
	assert.False(t, b.Once(context.Background()).Ready, "an unreachable API is not ready")
	require.Len(t, pub.got, 4)
}

// TestBeatKeepsDeltaAcrossPublishFailure: a failed publish does not lose
// the auth-failure count, and logs once per failure edge.
func TestBeatKeepsDeltaAcrossPublishFailure(t *testing.T) {
	pub := &capturePub{fail: true}
	log := &nopLogger{}
	var auth uint64 = 2
	b := &Beat{ReadyzURL: "http://127.0.0.1:1/readyz", Publisher: pub, Logger: log, Client: &http.Client{},
		AuthFailures: func() uint64 { return auth }}
	b.Once(context.Background())
	b.Once(context.Background())
	assert.Equal(t, 1, log.warns)
	pub.fail = false
	assert.EqualValues(t, 2, b.Once(context.Background()).AuthFailures)
}

type fakeCW struct {
	in *cloudwatch.PutMetricDataInput
}

func (f *fakeCW) PutMetricData(_ context.Context, in *cloudwatch.PutMetricDataInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.PutMetricDataOutput, error) {
	f.in = in
	return &cloudwatch.PutMetricDataOutput{}, nil
}

// TestCloudWatchContract pins the names the aws-cdk alarm keys on.
func TestCloudWatchContract(t *testing.T) {
	api := &fakeCW{}
	c := &CloudWatch{Namespace: "LLMSafeSpaces/API", Cluster: "prod", API: api}
	require.NoError(t, c.Publish(context.Background(), Sample{Ready: false, AuthFailures: 4}))
	assert.Equal(t, "LLMSafeSpaces/API", aws.ToString(api.in.Namespace))
	require.Len(t, api.in.MetricData, 2)
	got := map[string]float64{}
	for _, d := range api.in.MetricData {
		require.Len(t, d.Dimensions, 1)
		assert.Equal(t, "Cluster", aws.ToString(d.Dimensions[0].Name))
		assert.Equal(t, "prod", aws.ToString(d.Dimensions[0].Value))
		got[aws.ToString(d.MetricName)] = aws.ToFloat64(d.Value)
	}
	assert.Equal(t, map[string]float64{"ApiReady": 0, "DbAuthFailures": 4}, got)
}
