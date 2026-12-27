// Package adminmcp is the black-box conformance suite of the administration
// MCP endpoint (ADR-0064 M0.10, issue 3819). It runs against a live
// deployment (the browser test stack in CI) and imports nothing from the
// services it tests.
//
// The scripted client is package mcpclient: discovery from a 401 (RFC 9728,
// then RFC 8414), the native sign-in with PKCE and `resource` (the headless
// browser of conformance/nativeclient answers the sign-in and the consent
// pages), the protocol of each supported version, refresh and revocation.
// The suite itself is behind the `conformance` build tag, so a plain
// `go test ./...` compiles none of it and records no skip:
//
//	ELITEA_ADMINMCP_ORIGIN=http://localhost:8082 go test -tags conformance -count=1 -v ./...
//
// See "Administration MCP conformance client" in the development guide
// (apps/elitea-docs, e2e-stack) for the stack it needs and the variables it
// reads.
package adminmcp
