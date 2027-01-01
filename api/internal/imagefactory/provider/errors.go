// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"errors"
	"fmt"
	"strings"
)

// Error kinds. Providers return *Error whose Kind is one of these;
// errors.Is(err, ErrX) matches on Kind. The core's behavior per kind is
// fixed by the design's error taxonomy (§3.3).
var (
	// ErrInvalidRequest: caller bug or unsupported input (arch not
	// offered, context too big). 422 at save; never retried.
	ErrInvalidRequest = errors.New("invalid request")
	// ErrTransient: throttling, 5xx, network. Strict providers: the core
	// retries up to DispatchRetries with the same BuildID. Poll: back off.
	ErrTransient = errors.New("transient")
	// ErrQuotaExceeded: backend concurrency or account limit. 503 +
	// Retry-After.
	ErrQuotaExceeded = errors.New("quota exceeded")
	// ErrUnauthorized: credential or permission failure. 503 + alert;
	// never auto-retried (a deploy defect).
	ErrUnauthorized = errors.New("unauthorized")
	// ErrBuildNotFound: Status/Cancel ref unknown to the backend.
	// Cancel: treated as nil. Status: 3 consecutive → failed, infra.
	ErrBuildNotFound = errors.New("build not found")
	// ErrImageNotFound: the registry confirms the tag is absent.
	ErrImageNotFound = errors.New("image not found")
	// ErrRegistryUnavailable: the registry could not be read (auth, 5xx,
	// network). NEVER treated as "absent".
	ErrRegistryUnavailable = errors.New("registry unavailable")
	// ErrCallbackRejected: bad or missing callback token or signature. 403.
	ErrCallbackRejected = errors.New("callback rejected")
	// ErrIncompleteImage: the tag resolves but is not an index, lacks a
	// required platform, or a child manifest is missing (§3.11). The
	// build fails as infra; nothing is published; never retried.
	ErrIncompleteImage = errors.New("incomplete image")
	// ErrConflict: same BuildID re-dispatched with different parameters
	// (a core bug).
	ErrConflict = errors.New("conflict")
	// ErrUnsupported: method not offered (Status on push-only,
	// VerifyCallback on poll-only). The core skips that path.
	ErrUnsupported = errors.New("unsupported")
	// ErrConfig: static config invalid. Fatal at boot.
	ErrConfig = errors.New("invalid config")
	// ErrUnknownProvider: New was asked for an unregistered name. Fatal
	// at boot; the message lists Names().
	ErrUnknownProvider = errors.New("unknown provider")
)

// kinds is every sentinel a provider may use as an Error Kind.
var kinds = []error{
	ErrInvalidRequest, ErrTransient, ErrQuotaExceeded, ErrUnauthorized,
	ErrBuildNotFound, ErrImageNotFound, ErrRegistryUnavailable,
	ErrCallbackRejected, ErrIncompleteImage, ErrConflict, ErrUnsupported,
	ErrConfig,
}

// IsKind reports whether err is one of the taxonomy sentinels (exactly,
// not wrapped).
func IsKind(err error) bool {
	for _, k := range kinds {
		if err == k {
			return true
		}
	}
	return false
}

// KindOf returns the taxonomy sentinel err matches (errors.Is), or nil
// when it matches none.
func KindOf(err error) error {
	for _, k := range kinds {
		if errors.Is(err, k) {
			return k
		}
	}
	return nil
}

// Error is the error type every provider returns. Its message must never
// contain a credential (the conformance suite checks this).
type Error struct {
	Kind     error  // one of the Err* sentinels
	Op       string // the interface method, e.g. "Dispatch"; "" for config
	Provider string // the provider name; "" for core checks (VerifyMultiArch)
	Err      error  // underlying cause; may be nil
}

// NewError builds an *Error. err may be nil.
func NewError(kind error, providerName, op string, err error) *Error {
	return &Error{Kind: kind, Op: op, Provider: providerName, Err: err}
}

// Errorf builds an *Error whose cause is fmt.Errorf(format, args...).
func Errorf(kind error, providerName, op, format string, args ...any) *Error {
	return NewError(kind, providerName, op, fmt.Errorf(format, args...))
}

// Error renders "<provider>: <op>: <kind>: <cause>", omitting empty parts.
func (e *Error) Error() string {
	parts := make([]string, 0, 4)
	if e.Provider != "" {
		parts = append(parts, e.Provider)
	}
	if e.Op != "" {
		parts = append(parts, e.Op)
	}
	if e.Kind != nil {
		parts = append(parts, e.Kind.Error())
	}
	if e.Err != nil {
		parts = append(parts, e.Err.Error())
	}
	return strings.Join(parts, ": ")
}

// Is matches the Kind sentinel.
func (e *Error) Is(target error) bool { return e.Kind != nil && e.Kind == target }

// Unwrap exposes the cause.
func (e *Error) Unwrap() error { return e.Err }
