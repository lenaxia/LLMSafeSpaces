// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package readinessbeat publishes the API's readiness to CloudWatch as a
// heartbeat (2027-01-02 incident: the API was not ready for 72 minutes
// after an RDS credential rotation and nothing alerted).
//
// Every Interval each replica GETs its own /readyz — the exact check the
// kubelet's readiness probe runs, so "ready" here means "in the Service's
// endpoints" — and publishes, under Namespace with dimension Cluster:
//
//   - ApiReady       1 when /readyz answered 200, else 0;
//   - DbAuthFailures the SQLSTATE 28P01 connection failures since the
//     previous beat (dbcred.AuthFailures).
//
// The alarm side (llmsafespaces-aws-cdk) alarms on Maximum(ApiReady) < 1
// with MISSING data treated as breaching: no replica ready, or no replica
// alive to publish (crashloop, node or cluster down, IRSA broken), pages
// the owner through the existing SNS topic. That is why this is a push
// heartbeat and not an in-cluster alert: it needs nothing in the cluster
// to be healthy in order to fire.
package readinessbeat

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"

	"github.com/lenaxia/llmsafespaces/api/internal/services/database/dbcred"
)

// Metric names — the aws-cdk alarm keys on these; changing one is a
// cross-repo contract change.
const (
	MetricAPIReady       = "ApiReady"
	MetricDBAuthFailures = "DbAuthFailures"
	DimensionCluster     = "Cluster"
)

// Sample is one beat.
type Sample struct {
	Ready        bool
	AuthFailures uint64
}

// Publisher ships a Sample somewhere durable.
type Publisher interface {
	Publish(ctx context.Context, s Sample) error
}

// Logger is the subset of the API logger the beat uses.
type Logger interface {
	Warn(msg string, keysAndValues ...interface{})
	Info(msg string, keysAndValues ...interface{})
}

// Beat probes ReadyzURL every Interval and publishes the result.
type Beat struct {
	ReadyzURL string
	Interval  time.Duration
	Publisher Publisher
	Logger    Logger
	Client    *http.Client
	// AuthFailures reads the process-wide 28P01 counter (default
	// dbcred.AuthFailures).
	AuthFailures func() uint64

	lastAuth uint64
	failing  bool
}

// Run beats until ctx ends. The first beat is immediate so a freshly
// started replica is visible at once.
func (b *Beat) Run(ctx context.Context) {
	if b.AuthFailures == nil {
		b.AuthFailures = dbcred.AuthFailures
	}
	if b.Client == nil {
		b.Client = &http.Client{Timeout: 5 * time.Second}
	}
	b.lastAuth = b.AuthFailures()
	t := time.NewTicker(b.Interval)
	defer t.Stop()
	for {
		b.Once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once runs one probe + publish.
func (b *Beat) Once(ctx context.Context) Sample {
	total := b.AuthFailures()
	s := Sample{Ready: b.probe(ctx), AuthFailures: total - b.lastAuth}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := b.Publisher.Publish(pctx, s); err != nil {
		// The alarm treats a missing beat as breaching, so a persistent
		// publish failure pages on its own; log on the edge only.
		if !b.failing {
			b.Logger.Warn("readiness heartbeat: publish failed", "error", err.Error())
		}
		b.failing = true
		return s // keep the delta: the next successful beat carries it
	}
	if b.failing {
		b.Logger.Info("readiness heartbeat: publishing again")
	}
	b.failing = false
	b.lastAuth = total
	return s
}

func (b *Beat) probe(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.ReadyzURL, nil)
	if err != nil {
		return false
	}
	resp, err := b.Client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
	return resp.StatusCode == http.StatusOK
}

// CloudWatch publishes Samples with PutMetricData.
type CloudWatch struct {
	Namespace string
	Cluster   string
	API       interface {
		PutMetricData(ctx context.Context, in *cloudwatch.PutMetricDataInput, optFns ...func(*cloudwatch.Options)) (*cloudwatch.PutMetricDataOutput, error)
	}
}

// NewCloudWatch builds the publisher over the default AWS credential
// chain (IRSA in the chart's deployment).
func NewCloudWatch(ctx context.Context, region, namespace, cluster string) (*CloudWatch, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("readiness heartbeat: aws config: %w", err)
	}
	return &CloudWatch{Namespace: namespace, Cluster: cluster, API: cloudwatch.NewFromConfig(cfg)}, nil
}

// Publish implements Publisher.
func (c *CloudWatch) Publish(ctx context.Context, s Sample) error {
	ready := 0.0
	if s.Ready {
		ready = 1
	}
	dims := []cwtypes.Dimension{{Name: aws.String(DimensionCluster), Value: aws.String(c.Cluster)}}
	_, err := c.API.PutMetricData(ctx, &cloudwatch.PutMetricDataInput{
		Namespace: aws.String(c.Namespace),
		MetricData: []cwtypes.MetricDatum{
			{MetricName: aws.String(MetricAPIReady), Dimensions: dims, Value: aws.Float64(ready), Unit: cwtypes.StandardUnitCount},
			{MetricName: aws.String(MetricDBAuthFailures), Dimensions: dims, Value: aws.Float64(float64(s.AuthFailures)), Unit: cwtypes.StandardUnitCount},
		},
	})
	return err
}
