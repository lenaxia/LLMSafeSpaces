# LLMSafeSpaces API Middlewares

This document provides detailed technical specifications for all middleware components in the LLMSafeSpaces API system. Middlewares are executed in the order they're added to the Gin engine.

## Table of Contents

1. [Core Middlewares](#core-middlewares)
   - [Authentication](#authentication-middleware)
   - [Authorization Guards](#authorization-guards)
   - [Rate Limiting](#rate-limiting-middleware)
   - [Request Validation](#request-validation)
   - [Error Handling](#error-handling-middleware)
   - [Logging](#logging-middleware)

2. [Observability](#observability-middlewares)
   - [Metrics](#metrics-middleware)
   - [Tracing](#tracing-middleware)
   - [Request ID](#request-id-middleware)

3. [Security](#security-middlewares)
   - [CORS](#cors-middleware)
   - [Security Headers](#security-headers-middleware)
   - [WebSocket Security](#websocket-security-middleware)
   - [CSP Reporting](#csp-reporting-middleware)

4. [Infrastructure](#infrastructure-middlewares)
   - [Recovery](#recovery-middleware)
   - [Middleware Chaining](#middleware-chaining)

---

## Core Middlewares

### Authentication Middleware
**File**: `api/internal/services/auth/auth.go` (not this package)
**Purpose**: Authenticates the caller and populates the request context

Authentication is a method on the auth service, reached through
`interfaces.AuthService` (`api/internal/interfaces/interfaces.go`). This
package has no authentication middleware of its own: the old
package-level `middleware.AuthMiddleware` / `AuthConfig` copy was never
wired into the router and has been deleted (the repolint deleted-symbols
gate stops it from coming back).

- `services.GetAuth().AuthMiddleware()`: the required-auth gate. It reads
  a Bearer token from `Authorization` or the session cookie
  (`cfg.Auth.CookieName`, default `lsp_session`) and validates it as a JWT or
  an API key. On success it sets `userID`, `sessionID`, `userRole`,
  `jwt_signing_key_index` (and `jwt_signing_key` / `jwt_exp_unix` when
  available). It aborts with 401 if the token is missing, invalid or
  revoked, or the user is suspended or deleted, and with 503 if the user
  row cannot be read (fail closed).
- `services.GetAuth().OptionalAuthMiddleware()`: the same token handling,
  but it never aborts. Context keys are set only for a valid, non-suspended
  caller. Handlers behind it must handle a missing `userID` themselves.

There are no skip paths. Public routes are simply mounted on groups that
do not use the middleware.

**Usage** (see `api/internal/server/router.go`):
```go
g := router.Group("/api/v1/workspaces")
g.Use(services.GetAuth().AuthMiddleware())
```

### Authorization Guards
Authorization is a set of route guards. Each one runs **after**
`AuthMiddleware()` and reads the context keys it set. There is no
permission-string model (`RequirePermissions` / `AuthorizationMiddleware`
were never enforced and have been deleted).

| Guard | File | Check | Denial |
|-------|------|-------|--------|
| `AdminGuard()` | `admin_guard.go` | platform admin (`userRole == "admin"`) | 404, which hides that the route exists |
| `OrgMemberGuard(store)` | `org_guard.go` | caller is a member of org `:id` | 401 / 403 |
| `OrgAdminGuard(store)` | `org_guard.go` | caller is an admin of org `:id` | 401 / 403 |
| `FeatureGuard(reader, feature)` | `feature_guard.go` | org `:id`'s plan includes `feature` (must follow an org guard) | 402 |
| `WorkspaceAccessMiddleware(svc)` | `workspace_access.go` | ownership of workspace `:id` (design 0041); stores the resolved metadata in the request context | 401 / 403 / 404 |

**Usage**:
```go
admin := router.Group("/api/v1/admin/usage")
admin.Use(services.GetAuth().AuthMiddleware())
admin.Use(middleware.AdminGuard())

orgAdmin := router.Group("/api/v1/orgs/:id")
orgAdmin.Use(services.GetAuth().AuthMiddleware())
orgAdmin.Use(middleware.OrgAdminGuard(orgsHandler))
```

### Rate Limiting Middleware
**File**: `rate_limit.go`  
**Purpose**: Implements distributed rate limiting  
**Strategies**:
1. Token Bucket (default)
2. Fixed Window
3. Sliding Window

**Configuration** (`RateLimitConfig`):
```go
type RateLimitConfig struct {
  Enabled       bool
  DefaultLimit  int           // Requests per window
  DefaultWindow time.Duration // Time window
  BurstSize     int           // Token bucket capacity
  Strategy      string        // "token_bucket", "fixed_window", "sliding_window"
  ExemptRoles   []string      // Bypass roles
  CustomLimits  map[string]int // Per-client overrides
}
```

**Headers**:
- `X-RateLimit-Limit`
- `X-RateLimit-Remaining`
- `X-RateLimit-Reset`

### Request Validation
There is no validation middleware. Handlers bind and validate request
bodies themselves with `c.ShouldBindJSON(&req)` and gin's `binding:` struct
tags, and report failures through `bindingErrorResponse` /
`bindingErrorMessage` (`api/internal/handlers/binding_errors.go`).

### Error Handling Middleware
**File**: `error_handler.go`  
**Purpose**: Centralized error processing and formatting  
**Features**:
- APIError struct standardization
- Stack trace management
- Error response normalization
- Sensitive data redaction

**Error Types**:
```go
ErrorTypeAuthentication
ErrorTypeAuthorization
ErrorTypeValidation
ErrorTypeRateLimit
ErrorTypeNotFound
ErrorTypeInternal
```

### Logging Middleware
**File**: `logging.go`  
**Purpose**: Structured request/response logging  
**Features**:
- Request/response body capture
- Sensitive field masking
- Size-based truncation
- Contextual logging (request ID, user ID)

**Configuration** (`LoggingConfig`):
```go
type LoggingConfig struct {
  LogRequestBody  bool
  LogResponseBody bool
  MaxBodyLogSize  int         // Truncation threshold
  SensitiveFields []string    // Fields to mask
  SkipPaths       []string    // Excluded paths
}
```

---

## Observability Middlewares

### Metrics Middleware
**File**: `metrics.go`  
**Purpose**: Collects API performance metrics  
**Tracked Metrics**:
- HTTP request duration
- Response sizes
- WebSocket connections
- Code execution stats

**Prometheus Metrics**:
- `http_requests_total`
- `http_request_duration_seconds`
- `ws_connections_active`
- `code_executions_total`

### Tracing Middleware
**File**: `tracing.go`  
**Purpose**: Distributed tracing context management  
**Features**:
- Request ID generation/propagation
- OpenTelemetry integration
- Contextual logging
- Latency tracking

**Configuration** (`TracingConfig`):
```go
type TracingConfig struct {
  HeaderName         string // Context header
  PropagateHeader    bool   // Forward header
  GenerateIfMissing  bool   // Auto-generate IDs
  UseUUID            bool   // UUID vs random string
  EnableOpenTelemetry bool  // OTel integration
}
```

### Request ID Middleware
**File**: `request_id.go`  
**Purpose**: Unique request identification  
**Features**:
- UUIDv4 generation
- Header propagation
- Context storage
- Validation of incoming IDs

---

## Security Middlewares

### CORS Middleware
**File**: `cors.go`  
**Purpose**: Cross-Origin Resource Sharing control  
**Configuration** (`CORSConfig`):
```go
type CORSConfig struct {
  AllowedOrigins    []string
  AllowedMethods    []string
  AllowedHeaders    []string
  ExposedHeaders    []string
  AllowCredentials  bool
  MaxAge            int
  OptionsPassthrough bool // Custom OPTIONS handling
}
```

### Security Headers Middleware
**File**: `security.go`  
**Purpose**: HTTP header security hardening  
**Headers Set**:
- Content-Security-Policy
- Strict-Transport-Security
- X-Content-Type-Options
- X-Frame-Options
- Permissions-Policy

**Configuration** (`SecurityConfig`):
```go
type SecurityConfig struct {
  ContentSecurityPolicy string
  RequireHTTPS         bool
  TrustedProxies       []string
  PermissionsPolicy    string
  Development          bool // Relax restrictions
}
```

### WebSocket Security Middleware
**File**: `security.go`  
**Purpose**: Secures WebSocket connections  
**Features**:
- Origin validation
- Protocol version enforcement
- Connection lifecycle tracking

### CSP Reporting Middleware
**File**: `security.go`  
**Purpose**: Handles Content Security Policy violation reports  
**Endpoint**: `/api/v1/csp-report`  
**Logging**: Captures full violation details

---

## Infrastructure Middlewares

### Recovery Middleware
**File**: `recovery.go`  
**Purpose**: Panic recovery and stabilization  
**Features**:
- Stack trace capture
- Broken connection detection
- Custom recovery handlers
- Error normalization

**Configuration** (`RecoveryConfig`):
```go
type RecoveryConfig struct {
  IncludeStackTrace bool // Response visibility
  LogStackTrace     bool // Log visibility
  CustomRecoveryHandler func(*gin.Context, interface{})
}
```

### Middleware Chaining
**Key Considerations**:
1. Order-sensitive execution
2. Context propagation
3. Error handling hierarchy
4. Performance impact

**Recommended Order**:
1. Recovery
2. Security Headers
3. Tracing/Request ID
4. Logging
5. Auth (`services.GetAuth().AuthMiddleware()`, per route group)
6. Authorization guards (`AdminGuard`, org guards, `WorkspaceAccessMiddleware`)
7. Rate Limiting
8. Business Logic (handler-side binding/validation)

**Example Chain**:
```go
router.Use(
  middleware.RecoveryMiddleware(logger),
  middleware.SecurityMiddleware(logger),
  middleware.TracingMiddleware(logger),
  middleware.LoggingMiddleware(logger),
)
api := router.Group("/api/v1/...")
api.Use(services.GetAuth().AuthMiddleware())
```

---

## Dependency Graph

```mermaid
graph TD
    A[Request ID] --> B[Logging]
    B --> C[Auth]
    C --> G2[Authorization Guards]
    G2 --> D[Rate Limiting]
    D --> F[Business Logic]
    G[Error Handler] --> H[Recovery]
    I[Metrics] --> J[Monitoring]
    K[Tracing] --> L[Observability]
```

All middlewares integrate with the centralized logger and error handling systems. Security middlewares should be mounted early in the chain, while observability middlewares benefit from being first to capture full request lifecycle data.
