package cmd

import (
	"context"
	"maps"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type captureSystemConfigStore struct {
	data map[string]string
}

func (s *captureSystemConfigStore) Get(_ context.Context, key string) (string, error) {
	return s.data[key], nil
}

func (s *captureSystemConfigStore) Set(_ context.Context, key, value string) error {
	s.data[key] = value
	return nil
}

func (s *captureSystemConfigStore) Delete(_ context.Context, key string) error {
	delete(s.data, key)
	return nil
}

func (s *captureSystemConfigStore) List(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(s.data))
	maps.Copy(out, s.data)
	return out, nil
}

func TestSeedConfigForContextPersistsZeroInboundDebounce(t *testing.T) {
	t.Parallel()

	sc := &captureSystemConfigStore{data: map[string]string{}}
	cfg := config.Default()
	cfg.Gateway.InboundDebounceMs = 0

	seedConfigForContext(store.WithTenantID(context.Background(), store.MasterTenantID), sc, cfg, false)

	if got := sc.data["gateway.inbound_debounce_ms"]; got != "0" {
		t.Fatalf("gateway.inbound_debounce_ms = %q, want 0", got)
	}
}

func TestSeedConfigForContextDoesNotCreateSkillUploadTenantOverride(t *testing.T) {
	t.Parallel()

	sc := &captureSystemConfigStore{data: map[string]string{}}
	cfg := config.Default()
	cfg.Skills.MaxUploadSizeMB = 64

	seedConfigForContext(store.WithTenantID(context.Background(), store.MasterTenantID), sc, cfg, false)

	if _, ok := sc.data[config.SkillMaxUploadSizeSystemConfigKey]; ok {
		t.Fatalf("%s should not be seeded; missing key lets SKILL.md frontmatter override global config", config.SkillMaxUploadSizeSystemConfigKey)
	}
}

func TestSeedConfigForContextKeepsHostedCDPEndpointOutOfSystemConfigs(t *testing.T) {
	t.Parallel()

	const (
		legacyOrigin = "ws://chrome:9222"
		hostedCDP    = "wss://browser.example.test/session/path-credential?token=query-credential"
	)
	ctx := store.WithTenantID(context.Background(), store.MasterTenantID)
	sc := &captureSystemConfigStore{data: map[string]string{}}
	cfg := config.Default()
	cfg.Tools.Browser.RemoteURL = hostedCDP

	seedConfigForContext(ctx, sc, cfg, true)
	if _, exists := sc.data[config.BrowserRemoteURLSystemConfigKey]; exists {
		t.Fatal("startup seed wrote a private CDP endpoint to system configs")
	}

	legacy := config.Default()
	legacy.Tools.Browser.RemoteURL = legacyOrigin
	seedConfigForContext(ctx, sc, legacy, false)
	if sc.data[config.BrowserRemoteURLSystemConfigKey] != legacyOrigin {
		t.Fatal("legacy discovery origin was not synced")
	}

	seedConfigForContext(ctx, sc, cfg, false)
	if sc.data[config.BrowserRemoteURLSystemConfigKey] != legacyOrigin {
		t.Fatal("config apply overwrote the legacy origin with a private CDP endpoint")
	}

	cfg.ApplySystemConfigs(sc.data)
	if cfg.Tools.Browser.RemoteURL != hostedCDP {
		t.Fatal("system-config readback replaced the private CDP endpoint")
	}
}
