// Package auth provides the building blocks of admin authentication: password
// hashing, TOTP second factors, sessions, CSRF protection, login rate limiting
// and role-based access control.
//
// Data flow: the login handler in internal/api checks RateLimiter, then
// VerifyPassword and VerifyTOTP, and finally creates a session in SessionStore
// whose token travels in a cookie written by Cookies. Every later request passes
// Guard.Require, which resolves the cookie, enforces CSRF and checks the role.
//
// Boundaries: the package knows nothing about admin accounts or audit logs,
// which belong to internal/api, and uses only the Go standard library.
package auth
