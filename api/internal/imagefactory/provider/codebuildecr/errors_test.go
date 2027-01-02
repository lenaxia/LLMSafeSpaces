// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	cbtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

func httpErr(status int) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
		Err:      errors.New("http error"),
	}}
}

// sdkWrapped wraps err the way the SDK's operation errors do.
func sdkWrapped(service, op string, err error) error {
	return &smithy.OperationError{ServiceID: service, OperationName: op, Err: err}
}

// Every AWS error code design §5.6 names, plus the shapes the SDK really
// returns (operation-wrapped, HTTP-only, network, credential chain).
func TestClassifyAWS(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		// §5.6 "Dispatch errors"
		{"AccountLimitExceededException", &cbtypes.AccountLimitExceededException{}, provider.ErrQuotaExceeded},
		{"ThrottlingException", apiErr("ThrottlingException", smithy.FaultClient), provider.ErrTransient},
		{"5xx (server fault, unknown code)", apiErr("SomethingBroke", smithy.FaultServer), provider.ErrTransient},
		{"5xx (HTTP 503, no code)", httpErr(http.StatusServiceUnavailable), provider.ErrTransient},
		{"5xx (HTTP 500, no code)", httpErr(http.StatusInternalServerError), provider.ErrTransient},
		{"ServiceUnavailableException", apiErr("ServiceUnavailableException", smithy.FaultServer), provider.ErrTransient},
		{"InternalFailure", apiErr("InternalFailure", smithy.FaultServer), provider.ErrTransient},
		{"AccessDenied", apiErr("AccessDenied", smithy.FaultClient), provider.ErrUnauthorized},
		{"AccessDeniedException", apiErr("AccessDeniedException", smithy.FaultClient), provider.ErrUnauthorized},
		{"InvalidInputException", &cbtypes.InvalidInputException{}, provider.ErrInvalidRequest},
		// credentials (IRSA)
		{"STS InvalidIdentityToken inside the call", sdkWrapped("CodeBuild", "StartBuildBatch",
			fmt.Errorf("failed to refresh cached credentials, %w", sdkWrapped("STS", "AssumeRoleWithWebIdentity", &ststypes.InvalidIdentityTokenException{}))), provider.ErrUnauthorized},
		{"ExpiredTokenException", apiErr("ExpiredTokenException", smithy.FaultClient), provider.ErrUnauthorized},
		{"UnrecognizedClientException", apiErr("UnrecognizedClientException", smithy.FaultClient), provider.ErrUnauthorized},
		{"AccountSuspendedException", &cbtypes.AccountSuspendedException{}, provider.ErrUnauthorized},
		{"no credentials in the chain", sdkWrapped("CodeBuild", "StartBuildBatch", errors.New("failed to retrieve credentials: no EC2 IMDS role found, operation error ec2imds")), provider.ErrUnauthorized},
		{"HTTP 403, no code", httpErr(http.StatusForbidden), provider.ErrUnauthorized},
		// S3 PutObject
		{"S3 NoSuchBucket", apiErr("NoSuchBucket", smithy.FaultClient), provider.ErrUnauthorized},
		{"S3 SlowDown", apiErr("SlowDown", smithy.FaultServer), provider.ErrTransient},
		// other 4xx
		{"ValidationException", apiErr("ValidationException", smithy.FaultClient), provider.ErrInvalidRequest},
		{"HTTP 400, no code", httpErr(http.StatusBadRequest), provider.ErrInvalidRequest},
		{"HTTP 429, no code", httpErr(http.StatusTooManyRequests), provider.ErrTransient},
		// no response at all
		{"network", sdkWrapped("CodeBuild", "StartBuildBatch", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), provider.ErrTransient},
		{"network while fetching credentials", fmt.Errorf("failed to retrieve credentials: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("i/o timeout")}), provider.ErrTransient},
		{"context canceled", sdkWrapped("CodeBuild", "BatchGetBuildBatches", context.Canceled), provider.ErrTransient},
		{"deadline exceeded", context.DeadlineExceeded, provider.ErrTransient},
		{"operation-wrapped code", sdkWrapped("CodeBuild", "StartBuildBatch", &cbtypes.AccountLimitExceededException{}), provider.ErrQuotaExceeded},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := classifyAWS(c.err); got != c.want {
				t.Fatalf("classifyAWS(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
	if classifyAWS(nil) != nil {
		t.Fatal("classifyAWS(nil) != nil")
	}
}

// Operation-specific codes: what each method makes of them.
func TestOperationSpecificCodes(t *testing.T) {
	t.Run("Dispatch: ResourceNotFoundException (project missing) is a deploy defect", func(t *testing.T) {
		w := newWorld(t)
		w.f.inject("StartBuildBatch", &cbtypes.ResourceNotFoundException{Message: aws.String("project not found")})
		_, err := w.p.Dispatch(t.Context(), w.request())
		if !errors.Is(err, provider.ErrUnauthorized) {
			t.Fatalf("%v, want ErrUnauthorized", err)
		}
	})
	for _, c := range []struct {
		code error
		want error
	}{
		{&cbtypes.AccountLimitExceededException{}, provider.ErrQuotaExceeded},
		{apiErr("ThrottlingException", smithy.FaultClient), provider.ErrTransient},
		{apiErr("InternalFailure", smithy.FaultServer), provider.ErrTransient},
		{apiErr("AccessDeniedException", smithy.FaultClient), provider.ErrUnauthorized},
		{&cbtypes.InvalidInputException{}, provider.ErrInvalidRequest},
	} {
		t.Run("Dispatch: "+errorCode(c.code), func(t *testing.T) {
			w := newWorld(t)
			w.f.inject("StartBuildBatch", c.code)
			_, err := w.p.Dispatch(t.Context(), w.request())
			if !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
		})
	}
	t.Run("Dispatch: S3 put denied", func(t *testing.T) {
		w := newWorld(t)
		w.f.inject("PutObject", apiErr("AccessDenied", smithy.FaultClient))
		_, err := w.p.Dispatch(t.Context(), w.request())
		if !errors.Is(err, provider.ErrUnauthorized) || w.f.count("StartBuildBatch") != 0 {
			t.Fatalf("%v (StartBuildBatch calls %d): want ErrUnauthorized and no batch", err, w.f.count("StartBuildBatch"))
		}
	})

	for _, c := range []struct {
		name string
		err  error
		want error // nil: Cancel succeeds
	}{
		{"ResourceNotFoundException", &cbtypes.ResourceNotFoundException{}, nil},
		{"InvalidInputException (already complete)", &cbtypes.InvalidInputException{}, nil},
		{"ThrottlingException", apiErr("ThrottlingException", smithy.FaultClient), provider.ErrTransient},
		{"AccessDeniedException", apiErr("AccessDeniedException", smithy.FaultClient), provider.ErrUnauthorized},
	} {
		t.Run("Cancel: "+c.name, func(t *testing.T) {
			w := newWorld(t)
			_, h := w.dispatch()
			w.f.inject("StopBuildBatch", c.err)
			err := w.p.Cancel(t.Context(), h)
			if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("Cancel: %v, want %v", err, c.want)
			}
		})
	}

	for _, c := range []struct {
		name string
		err  error
		want error
	}{
		{"ImageNotFoundException", &ecrtypes.ImageNotFoundException{}, provider.ErrImageNotFound},
		{"RepositoryNotFoundException", &ecrtypes.RepositoryNotFoundException{}, provider.ErrRegistryUnavailable},
		{"ServerException", &ecrtypes.ServerException{}, provider.ErrRegistryUnavailable},
		{"AccessDeniedException", apiErr("AccessDeniedException", smithy.FaultClient), provider.ErrRegistryUnavailable},
		{"ThrottlingException", apiErr("ThrottlingException", smithy.FaultClient), provider.ErrRegistryUnavailable},
		{"network", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}, provider.ErrRegistryUnavailable},
	} {
		t.Run("ResolveImage: "+c.name, func(t *testing.T) {
			w := newWorld(t)
			w.f.inject("DescribeImages", c.err)
			_, err := w.p.ResolveImage(t.Context(), w.p.ImageTarget(provider.BuildKey{Hash: "s-1", BaseVersion: "1"}))
			if !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			other := provider.ErrRegistryUnavailable
			if c.want == provider.ErrRegistryUnavailable {
				other = provider.ErrImageNotFound
			}
			if errors.Is(err, other) {
				t.Fatalf("%v is both not-found and unavailable", err)
			}
		})
	}
}
