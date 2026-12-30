package mcp

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// A connection lives far longer than an OAuth access token, so a token copied
// into its static headers goes stale. OAuth connections instead carry a
// provider that is asked for the Authorization header on every request.

type authHeaderKey struct{}

type authHeaderFunc func(context.Context) map[string]string

// tokenRefreshTimeout bounds a refresh triggered by an outgoing request.
const tokenRefreshTimeout = 30 * time.Second

// WithOAuthToken makes connections created with ctx send the current access
// token of this server and user (userID "" = the shared token).
func WithOAuthToken(ctx context.Context, p OAuthTokenProvider, serverID, tenantID uuid.UUID, userID string) context.Context {
	fn := authHeaderFunc(func(reqCtx context.Context) map[string]string {
		// Detached from cancellation: a refresh token is single-use, so the
		// rotated pair must be saved even if the triggering request is aborted.
		tokCtx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), tokenRefreshTimeout)
		defer cancel()
		token, err := p.GetValidToken(store.WithTenantID(tokCtx, tenantID), serverID, tenantID, userID)
		if err != nil || token == "" {
			slog.Warn("mcp.oauth_token_unavailable", "server_id", serverID, "user", userID, "tenant", tenantID, "error", err)
			// Send no credential rather than the one the connection started with.
			return map[string]string{"Authorization": ""}
		}
		return map[string]string{"Authorization": "Bearer " + token}
	})
	return context.WithValue(ctx, authHeaderKey{}, fn)
}

func authHeaderFromContext(ctx context.Context) authHeaderFunc {
	fn, _ := ctx.Value(authHeaderKey{}).(authHeaderFunc)
	return fn
}
