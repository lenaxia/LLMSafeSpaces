# Middleware Tests

This directory contains comprehensive tests for all middleware components in the LLMSafeSpaces API.

## Test Structure

Each middleware component has its own test file:

- `admin_guard_test.go`, `org_guard_test.go`, `org_permission_matrix_test.go`, `workspace_access_test.go` - Tests for the authorization guards (authentication itself is tested in `api/internal/services/auth`)
- `cors_test.go` - Tests for CORS handling
- `error_handler_test.go` - Tests for error handling middleware
- `logging_test.go` - Tests for request/response logging
- `metrics_test.go` - Tests for metrics collection
- `rate_limit_test.go` - Tests for rate limiting strategies
- `recovery_test.go` - Tests for panic recovery
- `request_id_test.go` - Tests for request ID generation
- `security_test.go` - Tests for security headers and policies
- `tracing_test.go` - Tests for request tracing

## Running Tests

To run all middleware tests:

```bash
cd src/api/internal/middleware/tests
go test -v
```

To run a specific test file:

```bash
go test -v security_test.go middleware_test.go
```

To run tests with coverage:

```bash
go test -v -cover ./...
```

## Mock Objects

The tests use mock implementations of various interfaces:

- `MockLogger` - Mocks the logger interface
- `MockCacheService` - Mocks the cache service
- `MockMetricsService` - Mocks the metrics service

## Test Patterns

The tests follow these patterns:

1. **Setup** - Create mock objects and configure the middleware
2. **Execution** - Send requests through the middleware
3. **Assertion** - Verify the expected behavior

## Adding New Tests

When adding new tests:

1. Create test functions with descriptive names
2. Set up appropriate mocks and expectations
3. Create a minimal router with the middleware under test
4. Send requests and verify responses
5. Verify that mock expectations were met

## Test Coverage

The goal is to maintain >80% test coverage for all middleware components, testing:

- Happy paths
- Error conditions
- Edge cases
- Configuration options
