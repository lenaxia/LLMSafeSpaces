// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package utilities

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// ExtractJTI extracts the jti (JWT ID) claim from a JWT token without
// full validation (validation is already done by ValidateToken).
// Returns empty string if extraction fails.
func ExtractJTI(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		JTI string `json:"jti"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return ""
	}
	return claims.JTI
}

// ExtractExp returns the exp (expiration) claim of a JWT as a unix
// timestamp, without full signature validation (the caller has
// already validated the token via ValidateToken). Returns 0 if the
// token is malformed or the claim is missing — callers should treat
// 0 as "unknown" and fall back to a conservative default.
//
// Used by Epic 56 to size the soft-unlock durable row's TTL to the
// JWT's actual remaining lifetime, rather than a hardcoded ceiling.
func ExtractExp(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return 0
	}
	return claims.Exp
}

// IssuedAtMillisClaim is the private JWT claim carrying the issue time in
// unix milliseconds. The registered iat claim has one-second resolution,
// too coarse to order a token against a session-revocation epoch written
// in the same second (a token minted just before a password reset must be
// rejected; one minted just after must not be).
const IssuedAtMillisClaim = "iat_ms"

// ExtractIssuedAtMillis returns the JWT's issue time in unix milliseconds,
// without signature validation (the caller has already validated the
// token). It prefers the iat_ms claim and falls back to iat*1000 for tokens
// minted before iat_ms existed. Returns 0 if neither claim is present or
// the token is malformed; callers must treat 0 as "issued at an unknown
// time" and fail closed against a revocation epoch.
func ExtractIssuedAtMillis(token string) int64 {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0
	}
	var claims struct {
		IatMs float64 `json:"iat_ms"`
		Iat   float64 `json:"iat"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return 0
	}
	if claims.IatMs > 0 {
		return int64(claims.IatMs)
	}
	if claims.Iat > 0 {
		return int64(claims.Iat * 1000)
	}
	return 0
}
