package cmd

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/edition"
	"github.com/nextlevelbuilder/goclaw/internal/gateway"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type messageWebhookStub struct {
	store.WebhookStore
	webhook *store.WebhookData
}

func (s messageWebhookStub) GetByID(context.Context, uuid.UUID) (*store.WebhookData, error) {
	return s.webhook, nil
}

type messageWebhookCallsStub struct{ store.WebhookCallStore }
type messageWebhookChannelsStub struct{ store.ChannelInstanceStore }

// runGateway starts a complete server, so check the order of its initialization
// directly. The endpoint cannot be mounted if HTTP wiring runs first.
func gatewayCreatesChannelManagerBeforeHTTP(t *testing.T) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "gateway.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var manager, wiring token.Pos
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runGateway" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "channelMgr" {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "deps" {
							manager = n.Pos()
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "wireHTTPHandlersOnServer" {
					wiring = n.Pos()
				}
			}
			return true
		})
	}
	if !manager.IsValid() || !wiring.IsValid() {
		t.Fatal("could not find channel manager initialization or HTTP wiring in runGateway")
	}
	return manager < wiring
}

func TestGatewayMessageWebhookStartupOrder(t *testing.T) {
	if !gatewayCreatesChannelManagerBeforeHTTP(t) {
		t.Fatal("runGateway must create the channel manager before wiring HTTP handlers")
	}
}

func TestGatewayMessageWebhookRoutes(t *testing.T) {
	previous := edition.Current()
	t.Cleanup(func() { edition.SetCurrent(previous) })

	tests := []struct {
		name    string
		edition edition.Edition
		key     string
		startup bool
		want    int
	}{
		{"startup", edition.Standard, "0123456789abcdef0123456789abcdef", true, http.StatusUnauthorized},
		{"standard", edition.Standard, "0123456789abcdef0123456789abcdef", false, http.StatusUnauthorized},
		{"lite", edition.Lite, "0123456789abcdef0123456789abcdef", false, http.StatusNotFound},
		{"no encryption key", edition.Standard, "", false, http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			edition.SetCurrent(tt.edition)
			t.Setenv("GOCLAW_ENCRYPTION_KEY", tt.key)

			id := uuid.New()
			cfg := &config.Config{}
			msgBus := bus.New()
			server := gateway.NewServer(cfg, nil, nil, nil)
			d := &gatewayDeps{
				cfg:    cfg,
				server: server,
				msgBus: msgBus,
				pgStores: &store.Stores{
					Webhooks: messageWebhookStub{webhook: &store.WebhookData{
						ID: id, Kind: "message",
					}},
					WebhookCalls:     messageWebhookCallsStub{},
					ChannelInstances: messageWebhookChannelsStub{},
				},
			}
			managerBeforeHTTP := !tt.startup || gatewayCreatesChannelManagerBeforeHTTP(t)
			manager := channels.NewManager(msgBus)
			if managerBeforeHTTP {
				d.channelMgr = manager
			}

			d.wireHTTPHandlersOnServer(httpHandlers{}, nil, nil, nil, nil)
			d.channelMgr = manager

			mux := server.BuildMux()
			req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/message", strings.NewReader("{}"))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("POST /v1/webhooks/message = %d, want %d; body: %s", rec.Code, tt.want, rec.Body.String())
			}

			if tt.key == "" {
				return
			}
			adminReq := httptest.NewRequest(http.MethodPost, "/v1/webhooks/"+id.String()+"/test", strings.NewReader("{}"))
			adminReq.Header.Set("Content-Type", "application/json")
			adminReq = adminReq.WithContext(store.WithRole(adminReq.Context(), string(store.RoleOwner)))
			adminRec := httptest.NewRecorder()
			mux.ServeHTTP(adminRec, adminReq)
			wantAdmin := http.StatusForbidden
			if tt.want == http.StatusUnauthorized {
				// The message tester is wired and validates the empty request.
				wantAdmin = http.StatusBadRequest
			}
			if adminRec.Code != wantAdmin {
				t.Errorf("admin webhook test = %d, want %d; body: %s", adminRec.Code, wantAdmin, adminRec.Body.String())
			}
		})
	}
}
