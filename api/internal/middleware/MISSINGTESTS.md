## Missing Core Unit Tests

1. **~~Middleware Chaining Tests~~** ✅ **DONE** — `middleware_gaps_test.go`: TestMiddlewareChain_ExecutionOrder, TestMiddlewareChain_AbortStopsChain
   - Verify correct order of execution and context propagation between middleware

2. **~~Context Value Propagation Tests~~** ✅ **DONE** — `middleware_gaps_test.go`: TestContextPropagation_ValuesSurviveAcrossMiddleware, TestContextPropagation_OverwriteValue
   - Values set and retrieved from Gin context across middleware; edge cases where values are overwritten

3. **~~Error Handling Edge Cases~~** ✅ **DONE** — `middleware_gaps_test.go`: TestErrorHandler_WrappedErrors (nested error chains), TestErrorHandler_LargePayload (large payloads)
   - Concurrent error handling remains a gap (requires goroutine-safety assertions specific to the error handler implementation)

4. **~~Request Validation (gin binding) Additional Tests~~** ✅ **DONE** — `middleware_gaps_test.go`: TestValidation_NestedObject_RequiredField, TestValidation_ArrayDive, TestValidation_ArrayMinConstraint, TestValidation_ValidNestedObject
   - Nested object validation, array validation, custom validation rules

5. **Auth Additional Tests** (authentication lives in `api/internal/services/auth`)
   - Tests for token expiration
   - Tests for different authentication methods (API key, JWT, OAuth)
   - ~~Tests for org permission hierarchies (OrgMemberGuard / OrgAdminGuard)~~ ✅ **DONE (US-46.12)** — `tests/org_permission_matrix_test.go`

6. **Rate Limiting Additional Tests**
   - Tests for distributed rate limiting
   - ~~Tests for rate limit bursting behavior~~ ✅ **DONE (US-46.12)**
   - ~~Tests for rate limit reset behavior~~ ✅ **DONE (US-46.12)**

## Deferred (lower-signal — would require live infrastructure)
- E2E API flow tests (require live K8s + Postgres + Redis)
- Middleware × database/cache integration tests
- Load and performance tests
- CSRF/XSS/SQL injection security tests (covered by penetration testing)
