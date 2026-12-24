//go:build ccp_react && linux

package main

import "testing"

// Exercise the actual opt-in entry with embedded assets. Default-disabled
// routes, separate credentials and anonymous denial must remain unchanged;
// a scoped upstream denial must fail closed instead of reading the socket.
func TestReactLiveConsoleGPUReferenceCredentialBoundary(t *testing.T) {
	testLiveConsoleGPUReferenceCredentialBoundary(t, true)
}
