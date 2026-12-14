package server_test

import (
	"testing"

	"github.com/levonn-dev/vgkeep/libs/go/reqtest"
)

// TestClassicalKeyExchangeRefused pins this module's `godebug tlskex=pq` line: without it
// an outbound connection could quietly fall back to a classical key exchange.
func TestClassicalKeyExchangeRefused(t *testing.T) {
	reqtest.AssertClassicalKeyExchangeRefused(t)
}
