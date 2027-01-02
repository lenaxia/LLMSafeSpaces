// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package codebuildecr

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// AWS error codes the provider classifies (design §3.3, §5.6). They are
// the smithy.APIError codes the SDK surfaces; codes from STS
// (web-identity credential exchange) appear wrapped inside the calling
// service's error and are matched the same way.
const (
	codeAccountLimitExceeded = "AccountLimitExceededException" // CodeBuild concurrency/account limit
	codeInvalidInput         = "InvalidInputException"         // CodeBuild
	codeResourceNotFound     = "ResourceNotFoundException"     // CodeBuild
	codeAccountSuspended     = "AccountSuspendedException"     // CodeBuild
	codeImageNotFound        = "ImageNotFoundException"        // ECR
)

var quotaCodes = set(
	codeAccountLimitExceeded,
	"ServiceQuotaExceededException",
)

var transientCodes = set(
	"ThrottlingException", "Throttling", "ThrottledException", "TooManyRequestsException",
	"RequestLimitExceeded", "RequestThrottled", "RequestThrottledException", "SlowDown",
	"ServiceUnavailable", "ServiceUnavailableException", "InternalFailure", "InternalError",
	"InternalServerError", "InternalServerException", "ServerException", "RequestTimeout",
	"RequestTimeoutException", "PriorRequestNotComplete", "IDPCommunicationError",
	"EC2ThrottledException", "ProvisionedThroughputExceededException",
)

var unauthorizedCodes = set(
	"AccessDenied", "AccessDeniedException", "UnrecognizedClientException",
	"InvalidClientTokenId", "SignatureDoesNotMatch", "InvalidSignatureException",
	"ExpiredToken", "ExpiredTokenException", "InvalidIdentityToken", "AuthFailure",
	"MissingAuthenticationToken", "InvalidAccessKeyId", "NotAuthorized",
	"IDPRejectedClaim", "AuthorizationError", "RegionDisabledException", codeAccountSuspended,
	"NoSuchBucket", // the configured context bucket does not exist: a deploy defect
)

var invalidCodes = set(
	codeInvalidInput, "ValidationException", "InvalidParameterException",
	"InvalidParameterValueException", "InvalidRequest", "InvalidArgument",
)

func set(codes ...string) map[string]bool {
	m := make(map[string]bool, len(codes))
	for _, c := range codes {
		m[c] = true
	}
	return m
}

// errorCode returns the outermost AWS API error code in err, or "".
func errorCode(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return ""
}

// httpStatus returns the HTTP status of the AWS response behind err, or 0.
func httpStatus(err error) int {
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		return re.HTTPStatusCode()
	}
	return 0
}

// classifyAWS maps an AWS SDK error to the taxonomy (design §3.3, §5.6).
// Operation-specific codes (ResourceNotFoundException, ECR's
// ImageNotFoundException) are handled by the callers before this.
//
//   - AccountLimitExceededException → ErrQuotaExceeded
//   - throttling, 5xx, a network failure, a canceled or expired request
//     context → ErrTransient
//   - AccessDenied and every credential failure (including an IRSA web
//     identity exchange STS rejects, and no credentials at all) →
//     ErrUnauthorized: a deploy defect, never auto-retried
//   - InvalidInputException and other 4xx → ErrInvalidRequest
func classifyAWS(err error) error {
	if err == nil {
		return nil
	}
	if code := errorCode(err); code != "" {
		switch {
		case quotaCodes[code]:
			return provider.ErrQuotaExceeded
		case transientCodes[code]:
			return provider.ErrTransient
		case unauthorizedCodes[code]:
			return provider.ErrUnauthorized
		case invalidCodes[code]:
			return provider.ErrInvalidRequest
		}
		var ae smithy.APIError
		if errors.As(err, &ae) && ae.ErrorFault() == smithy.FaultServer {
			return provider.ErrTransient
		}
	}
	switch status := httpStatus(err); {
	case status == http.StatusTooManyRequests || status >= 500:
		return provider.ErrTransient
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return provider.ErrUnauthorized
	case status >= 400:
		return provider.ErrInvalidRequest
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return provider.ErrTransient
	}
	// A network failure (also one reaching STS while exchanging the web
	// identity for credentials) may succeed later.
	var ne net.Error
	if errors.As(err, &ne) {
		return provider.ErrTransient
	}
	if isCredentialError(err) {
		return provider.ErrUnauthorized
	}
	// A network error, or anything else with no response: the request
	// never got an answer, so it may succeed later.
	return provider.ErrTransient
}

// isCredentialError reports the SDK's credential-resolution failures,
// which carry no API code when no provider in the chain yields
// credentials (e.g. the pod has no IRSA annotation and IMDS is blocked).
// The SDK exposes no exported type for them; the messages are stable
// parts of aws-sdk-go-v2 (aws/signer/v4/middleware.go,
// aws/credential_cache.go, credentials/ec2rolecreds).
func isCredentialError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "failed to retrieve credentials") ||
		strings.Contains(msg, "failed to refresh cached credentials") ||
		strings.Contains(msg, "no EC2 IMDS role found")
}

// fail builds the provider's *provider.Error.
func fail(kind error, op string, err error) error { return provider.NewError(kind, Name, op, err) }

// failAWS classifies err and wraps it.
func failAWS(op string, err error) error { return fail(classifyAWS(err), op, err) }
