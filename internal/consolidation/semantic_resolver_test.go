package consolidation

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/nextlevelbuilder/goclaw/internal/eventbus"
	"github.com/nextlevelbuilder/goclaw/internal/knowledgegraph"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func episodicCreatedEvent(tenantID uuid.UUID) eventbus.DomainEvent {
	return eventbus.DomainEvent{
		Type:     eventbus.EventEpisodicCreated,
		TenantID: tenantID.String(),
		AgentID:  uuid.New().String(),
		UserID:   "test-user",
		Payload: &eventbus.EpisodicCreatedPayload{
			EpisodicID: "ep-lazy",
			Summary:    "Alice works at TechCorp",
		},
	}
}

// With no fixed extractor, the worker builds one per event for the event's tenant.
func TestSemanticWorkerHandle_ResolvesExtractorPerEvent(t *testing.T) {
	tenantID := uuid.New()
	mockKG := &mockKGStore{}
	ext := &mockExtractor{result: &knowledgegraph.ExtractionResult{
		Entities: []store.Entity{{Name: "Alice", EntityType: "Person"}},
	}}
	var gotTenant uuid.UUID
	worker := &semanticWorker{
		kgStore:  mockKG,
		eventBus: newMockDomainEventBus(),
		resolveExtractor: func(_ context.Context, tid uuid.UUID) EntityExtractor {
			gotTenant = tid
			return ext
		},
	}

	if err := worker.Handle(context.Background(), episodicCreatedEvent(tenantID)); err != nil {
		t.Fatalf("Handle failed: %v", err)
	}
	if gotTenant != tenantID {
		t.Errorf("resolver tenant = %s, want %s", gotTenant, tenantID)
	}
	if len(ext.inputs) != 1 {
		t.Errorf("extractor calls = %d, want 1", len(ext.inputs))
	}
	if len(mockKG.ingestedEntities) != 1 {
		t.Errorf("ingested entities = %d, want 1", len(mockKG.ingestedEntities))
	}
}

// No provider for the tenant yet: the event is skipped without error.
func TestSemanticWorkerHandle_NoProviderSkips(t *testing.T) {
	mockKG := &mockKGStore{}
	worker := &semanticWorker{
		kgStore:          mockKG,
		eventBus:         newMockDomainEventBus(),
		resolveExtractor: func(context.Context, uuid.UUID) EntityExtractor { return nil },
	}

	if err := worker.Handle(context.Background(), episodicCreatedEvent(uuid.New())); err != nil {
		t.Fatalf("Handle failed: %v", err)
	}
	if len(mockKG.ingestedEntities) != 0 {
		t.Errorf("ingested entities = %d, want 0", len(mockKG.ingestedEntities))
	}
}

// A fixed extractor takes precedence over per-event resolution.
func TestSemanticWorkerHandle_FixedExtractorWins(t *testing.T) {
	fixed := &mockExtractor{result: &knowledgegraph.ExtractionResult{}}
	called := false
	worker := &semanticWorker{
		kgStore:   &mockKGStore{},
		extractor: fixed,
		eventBus:  newMockDomainEventBus(),
		resolveExtractor: func(context.Context, uuid.UUID) EntityExtractor {
			called = true
			return nil
		},
	}

	if err := worker.Handle(context.Background(), episodicCreatedEvent(uuid.New())); err != nil {
		t.Fatalf("Handle failed: %v", err)
	}
	if called {
		t.Error("resolver called although a fixed extractor is set")
	}
	if len(fixed.inputs) != 1 {
		t.Errorf("fixed extractor calls = %d, want 1", len(fixed.inputs))
	}
}

// The resolver sees a provider registered after it was created — the
// fresh-install case where the provider is added through the web UI after
// the gateway has started.
func TestNewExtractorResolver_PicksUpProviderAddedLater(t *testing.T) {
	reg := providers.NewRegistry(func(context.Context) uuid.UUID { return providers.MasterTenantID })
	resolve := newExtractorResolver(reg, nil, nil)

	if got := resolve(context.Background(), providers.MasterTenantID); got != nil {
		t.Fatalf("resolver with empty registry = %v, want nil", got)
	}

	reg.Register(&mockProvider{chatResp: &providers.ChatResponse{Content: "{}"}})

	if got := resolve(context.Background(), providers.MasterTenantID); got == nil {
		t.Fatal("resolver returned nil after a provider was registered")
	}
}

// Register wires the semantic worker even when no provider exists at startup.
func TestRegister_NoProviderAtStartupStillSubscribes(t *testing.T) {
	bus := newMockDomainEventBus()
	reg := providers.NewRegistry(func(context.Context) uuid.UUID { return providers.MasterTenantID })

	cleanup := Register(ConsolidationDeps{
		EpisodicStore: &mockEpisodicStore{},
		KGStore:       &mockKGStore{},
		EventBus:      bus,
		Registry:      reg,
	})
	defer cleanup()

	for _, ev := range []eventbus.EventType{eventbus.EventSessionCompleted, eventbus.EventEpisodicCreated} {
		if len(bus.handlers[ev]) == 0 {
			t.Errorf("no handler subscribed for %s", ev)
		}
	}
}
