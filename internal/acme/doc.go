// Package acme obtains and renews TLS certificates from an ACME v2 certificate authority
// (RFC 8555), proving domain ownership with DNS-01 challenges.
//
// Data flow: Manager accepts a request, stores its record and works in the background: client
// talks to the authority, a DNSChallengeProvider publishes the TXT records, and the result is
// written to <data dir>/certs/<id>/. Run renews certificates that are about to expire.
//
// Boundaries: the package only writes files and reports certificates meant for the subscription
// server through Options.OnSubCertificate; reloading other programs that use the files is up
// to the operator. All requests go through the HTTP client given by the caller, so the outbound
// proxy applies. Private keys and DNS API tokens never leave the data directory, except for a
// token on its way to the DNS provider. See spec/features/acme-certificates.md.
package acme
