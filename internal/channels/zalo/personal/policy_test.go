package personal

import (
	"context"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/config"
)

func TestCheckGroupPolicy_AllowlistedGroupAllowsEveryMember(t *testing.T) {
	ch := newTestChannel(t, config.ZaloPersonalConfig{
		AllowFrom:   config.FlexibleStringSlice{"listed-user", "listed-group"},
		DMPolicy:    "open",
		GroupPolicy: "allowlist",
	})
	ctx := context.Background()

	if !ch.checkGroupPolicy(ctx, "unlisted-member", "listed-group") {
		t.Error("a member of an allowlisted group must be allowed")
	}
	if !ch.checkGroupPolicy(ctx, "listed-user", "other-group") {
		t.Error("an allowlisted user must still be allowed in other groups")
	}
	if ch.checkGroupPolicy(ctx, "unlisted-member", "other-group") {
		t.Error("an unlisted member of an unlisted group must be rejected")
	}
}
