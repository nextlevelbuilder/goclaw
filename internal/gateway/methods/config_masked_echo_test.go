package methods

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/gateway"
	"github.com/nextlevelbuilder/goclaw/internal/permissions"
	"github.com/nextlevelbuilder/goclaw/pkg/protocol"
)

func TestConfigPatchAndApplyKeepEchoedMaskedSecrets(t *testing.T) {
	raw := `{"providers":{"novita":{"api_key":"***"}},"channels":{"slack":{"user_token":"***"}}}`

	for _, method := range []string{protocol.MethodConfigPatch, protocol.MethodConfigApply} {
		t.Run(method, func(t *testing.T) {
			cfgPath := filepath.Join(t.TempDir(), "config.json")
			cfg := config.Default()
			cfg.Providers.Novita.APIKey = "novita-key"
			cfg.Channels.Slack.UserToken = "slack-token"

			methods := NewConfigMethods(cfg, cfgPath, nil, nil)
			handler := methods.handlePatch
			if method == protocol.MethodConfigApply {
				handler = methods.handleApply
			}
			params, err := json.Marshal(map[string]any{"raw": raw})
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}
			client := gateway.NewTestClient(permissions.RoleOwner, uuid.Nil, "system")
			handler(context.Background(), client, &protocol.RequestFrame{
				Type:   protocol.FrameTypeRequest,
				ID:     "req-echo",
				Method: method,
				Params: params,
			})

			loaded, err := config.Load(cfgPath)
			if err != nil {
				t.Fatalf("load config: %v", err)
			}
			if got := loaded.Providers.Novita.APIKey; got != "novita-key" {
				t.Errorf("novita api_key after restart = %q, want novita-key", got)
			}
			if got := loaded.Channels.Slack.UserToken; got != "slack-token" {
				t.Errorf("slack user_token after restart = %q, want slack-token", got)
			}
		})
	}
}
