// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// The AWS calls the provider makes, one narrow interface per service.
// Each is exactly the set of actions ImageFactoryApiRole allows (design
// §5.10), so a test fake that implements them is the whole AWS surface.

// codeBuildAPI: codebuild:StartBuildBatch, StopBuildBatch,
// BatchGetBuildBatches, BatchGetBuilds, BatchGetProjects on the one
// factory project.
type codeBuildAPI interface {
	StartBuildBatch(ctx context.Context, in *codebuild.StartBuildBatchInput, opts ...func(*codebuild.Options)) (*codebuild.StartBuildBatchOutput, error)
	StopBuildBatch(ctx context.Context, in *codebuild.StopBuildBatchInput, opts ...func(*codebuild.Options)) (*codebuild.StopBuildBatchOutput, error)
	BatchGetBuildBatches(ctx context.Context, in *codebuild.BatchGetBuildBatchesInput, opts ...func(*codebuild.Options)) (*codebuild.BatchGetBuildBatchesOutput, error)
	BatchGetBuilds(ctx context.Context, in *codebuild.BatchGetBuildsInput, opts ...func(*codebuild.Options)) (*codebuild.BatchGetBuildsOutput, error)
	BatchGetProjects(ctx context.Context, in *codebuild.BatchGetProjectsInput, opts ...func(*codebuild.Options)) (*codebuild.BatchGetProjectsOutput, error)
}

// s3API: s3:PutObject on <bucket>/contexts/*.
type s3API interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

// ecrAPI: ecr:DescribeImages and ecr:BatchGetImage on the one repository.
type ecrAPI interface {
	DescribeImages(ctx context.Context, in *ecr.DescribeImagesInput, opts ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error)
	BatchGetImage(ctx context.Context, in *ecr.BatchGetImageInput, opts ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error)
}

// logsAPI: logs:GetLogEvents on the factory log group's streams.
type logsAPI interface {
	GetLogEvents(ctx context.Context, in *cloudwatchlogs.GetLogEventsInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.GetLogEventsOutput, error)
}

// stsAPI: sts:GetCallerIdentity (Probe only).
type stsAPI interface {
	GetCallerIdentity(ctx context.Context, in *sts.GetCallerIdentityInput, opts ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error)
}

// clients bundles the provider's AWS clients.
type clients struct {
	codebuild codeBuildAPI
	s3        s3API
	ecr       ecrAPI
	logs      logsAPI
	sts       stsAPI
}

// assumeRoleSessionName names the optional roleArn session in CloudTrail.
const assumeRoleSessionName = "llmsafespaces-imagefactory"

// newAWSClients builds the provider's own aws.Config (design §3.7): the
// default credential chain — on EKS, the API ServiceAccount's IRSA web
// identity — in the configured region, optionally chaining an AssumeRole
// of cfg.RoleArn. It never shares the SES or KMS clients' config.
//
// It performs no network I/O: LoadDefaultConfig only reads the
// environment and shared config files (the region is explicit, so IMDS is
// never asked for one), and credentials are resolved lazily on the first
// signed request.
func newAWSClients(cfg config, deps provider.Deps) (clients, error) {
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(cfg.Region)}
	if deps.HTTPClient != nil {
		opts = append(opts, awsconfig.WithHTTPClient(deps.HTTPClient))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(), opts...)
	if err != nil {
		return clients{}, err
	}
	if cfg.RoleArn != "" {
		awsCfg.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(sts.NewFromConfig(awsCfg), cfg.RoleArn,
			func(o *stscreds.AssumeRoleOptions) { o.RoleSessionName = assumeRoleSessionName }))
	}
	return clients{
		codebuild: codebuild.NewFromConfig(awsCfg),
		s3:        s3.NewFromConfig(awsCfg),
		ecr:       ecr.NewFromConfig(awsCfg),
		logs:      cloudwatchlogs.NewFromConfig(awsCfg),
		sts:       sts.NewFromConfig(awsCfg),
	}, nil
}
