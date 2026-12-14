package cmd

import (
	"path/filepath"
	"testing"
)

func TestGatewayClientAddrWithIPv6Host(t *testing.T) {
	oldServer := gatewayServerOverride
	t.Cleanup(func() { gatewayServerOverride = oldServer })
	gatewayServerOverride = ""
	t.Setenv("GOCLAW_SERVER", "")
	t.Setenv("GOCLAW_GATEWAY_URL", "")
	t.Setenv("GOCLAW_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("GOCLAW_PORT", "18790")

	for host, want := range map[string]string{
		"0.0.0.0":   "127.0.0.1:18790",
		"::":        "127.0.0.1:18790",
		"[::]":      "127.0.0.1:18790",
		"::1":       "[::1]:18790",
		"[::1]":     "[::1]:18790",
		"localhost": "localhost:18790",
	} {
		t.Setenv("GOCLAW_HOST", host)
		if got := loopbackAddr(host, 18790); got != want {
			t.Errorf("loopbackAddr(%q) = %q, want %q", host, got, want)
		}
		if got := resolveGatewayBaseURL(); got != "http://"+want {
			t.Errorf("resolveGatewayBaseURL() with host %q = %q, want %q", host, got, "http://"+want)
		}
	}
}
