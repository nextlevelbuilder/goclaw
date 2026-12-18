package agent

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// defaultsAgentStore implements only the methods NewManagedResolver calls;
// the embedded nil interface panics if anything else is touched.
type defaultsAgentStore struct {
	store.AgentStore
	ag *store.AgentData
}

func (s *defaultsAgentStore) GetByKey(context.Context, string) (*store.AgentData, error) {
	return s.ag, nil
}

func (s *defaultsAgentStore) GetByID(context.Context, uuid.UUID) (*store.AgentData, error) {
	return s.ag, nil
}

func (s *defaultsAgentStore) GetAgentContextFiles(context.Context, uuid.UUID) ([]store.AgentContextFileData, error) {
	return nil, nil
}

// defaultsProvider is a minimal providers.Provider for resolver tests.
type defaultsProvider struct{}

func (defaultsProvider) Chat(context.Context, providers.ChatRequest) (*providers.ChatResponse, error) {
	return nil, nil
}

func (defaultsProvider) ChatStream(context.Context, providers.ChatRequest, func(providers.StreamChunk)) (*providers.ChatResponse, error) {
	return nil, nil
}

func (defaultsProvider) DefaultModel() string { return "test-model" }
func (defaultsProvider) Name() string         { return "test" }

// TestNewManagedResolver_RequestBudgetFallback guards Issue #1790: the main
// agent loop must honor config.json agents.defaults.max_tokens/context_window
// when the agent DB row leaves them unset, and the row must win when set.
func TestNewManagedResolver_RequestBudgetFallback(t *testing.T) {
	tests := []struct {
		name       string
		ag         *store.AgentData
		defaults   config.AgentDefaults
		wantWindow int
		wantMax    int
	}{
		{
			name:       "unset row uses config defaults",
			ag:         &store.AgentData{AgentKey: "default", Status: store.AgentStatusActive, Provider: "test"},
			defaults:   config.AgentDefaults{ContextWindow: 120000, MaxTokens: 16384},
			wantWindow: 120000,
			wantMax:    16384,
		},
		{
			name:       "row wins over config defaults",
			ag:         &store.AgentData{AgentKey: "default", Status: store.AgentStatusActive, Provider: "test", ContextWindow: 128000, MaxTokens: 4096},
			defaults:   config.AgentDefaults{ContextWindow: 120000, MaxTokens: 16384},
			wantWindow: 128000,
			wantMax:    4096,
		},
		{
			name:       "no row and no config falls back to constants",
			ag:         &store.AgentData{AgentKey: "default", Status: store.AgentStatusActive, Provider: "test"},
			defaults:   config.AgentDefaults{},
			wantWindow: config.DefaultContextWindow,
			wantMax:    config.DefaultMaxTokens,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := providers.NewRegistry(func(context.Context) uuid.UUID { return uuid.Nil })
			reg.Register(defaultsProvider{})
			resolve := NewManagedResolver(ResolverDeps{
				AgentStore:    &defaultsAgentStore{ag: tt.ag},
				ProviderReg:   reg,
				AgentDefaults: tt.defaults,
			})
			a, err := resolve(context.Background(), "default")
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			budgeted, ok := a.(BudgetedAgent)
			if !ok {
				t.Fatalf("resolved agent %T does not implement BudgetedAgent", a)
			}
			if got := budgeted.ContextWindow(); got != tt.wantWindow {
				t.Errorf("context window = %d, want %d", got, tt.wantWindow)
			}
			if got := budgeted.MaxTokens(); got != tt.wantMax {
				t.Errorf("max tokens = %d, want %d", got, tt.wantMax)
			}
		})
	}
}