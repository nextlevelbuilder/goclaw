package gateway

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/config"
)

func TestServerStartAcceptsIPv6Host(t *testing.T) {
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	ln.Close()

	for _, host := range []string{"::1", "[::1]", "::", "[::]", "127.0.0.1"} {
		t.Run(host, func(t *testing.T) {
			cfg := config.Default()
			cfg.Gateway.Host = host
			cfg.Gateway.Port = 0

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			errCh := make(chan error, 1)
			go func() { errCh <- NewServer(cfg, nil, nil, nil).Start(ctx) }()

			// A bad listen address fails right away; a good one keeps serving.
			select {
			case err := <-errCh:
				t.Fatalf("Start() with host %q returned early: %v", host, err)
			case <-time.After(300 * time.Millisecond):
			}
			cancel()
			if err := <-errCh; err != nil {
				t.Fatalf("Start() with host %q: %v", host, err)
			}
		})
	}
}
