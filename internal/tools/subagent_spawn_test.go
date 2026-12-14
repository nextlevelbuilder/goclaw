package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
	"github.com/nextlevelbuilder/goclaw/internal/tracing"
)

type recordingSubagentProvider struct {
	model        string
	systemPrompt string
	response     string
	calls        int
}

func (p *recordingSubagentProvider) Name() string         { return "recording" }
func (p *recordingSubagentProvider) DefaultModel() string { return "provider-default" }
func (p *recordingSubagentProvider) Chat(_ context.Context, req providers.ChatRequest) (*providers.ChatResponse, error) {
	p.calls++
	p.model = req.Model
	if len(req.Messages) > 0 {
		p.systemPrompt = req.Messages[0].Content
	}
	content := p.response
	if content == "" {
		content = "done"
	}
	return &providers.ChatResponse{Content: content, FinishReason: "stop"}, nil
}

func TestRunSyncKeepsParentAgentWorkspace(t *testing.T) {
	provider := &recordingSubagentProvider{}
	manager := NewSubagentManager(provider, nil, "manager-default", nil, NewRegistry, SubagentConfig{
		MaxConcurrent:       20,
		MaxSpawnDepth:       1,
		MaxChildrenPerAgent: 5,
	})
	workspace := t.TempDir()
	ctx := WithToolWorkspace(subagentTestContext("parent"), workspace)

	if _, _, _, err := manager.RunSync(
		ctx, "parent", 0, "test workspace", "workspace", "", "test", "chat",
	); err != nil {
		t.Fatalf("RunSync() error = %v", err)
	}
	if !strings.Contains(provider.systemPrompt, workspace) {
		t.Fatalf("subagent prompt omitted parent workspace %q: %s", workspace, provider.systemPrompt)
	}
}

func TestDelegatedAgentStartsOwnSpawnTree(t *testing.T) {
	provider := &recordingSubagentProvider{}
	manager := NewSubagentManager(provider, nil, "manager-default", nil, NewRegistry, SubagentConfig{
		MaxConcurrent:       20,
		MaxSpawnDepth:       1,
		MaxChildrenPerAgent: 5,
	})

	tenantID := uuid.New()
	agentA := uuid.New()
	agentB := uuid.New()
	ctx := store.WithTenantID(context.Background(), tenantID)
	ctx = store.WithAgentID(ctx, agentA)
	ctx = store.WithAgentKey(ctx, "agent-a")
	ctx = WithToolAgentKey(ctx, "agent-a")
	ctx = withSubagentExecution(ctx, TaskScope{
		TenantID: tenantID, RootAgentID: agentA, RootAgentKey: "agent-a",
	}, "agent-a-leaf", 1, nil)
	ctx = WithSubagentConfig(ctx, &config.SubagentsConfig{
		MaxConcurrent:       2,
		MaxSpawnDepth:       4,
		MaxChildrenPerAgent: 3,
	})

	ctx = withDelegatedAgentExecution(ctx, nil)
	if inherited := SubagentConfigFromCtx(ctx); inherited != nil {
		t.Fatalf("delegated agent inherited source config: %#v", inherited)
	}
	ctx = store.WithAgentID(ctx, agentB)
	ctx = store.WithAgentKey(ctx, "agent-b")
	ctx = store.WithAgentContextWindow(ctx, 200_000)
	ctx = store.WithAgentMaxTokens(ctx, 32_000)
	ctx = WithToolAgentKey(ctx, "agent-b")
	ctx = WithSubagentConfig(ctx, &config.SubagentsConfig{
		MaxConcurrent:       20,
		MaxSpawnDepth:       1,
		MaxChildrenPerAgent: 5,
	})

	if _, _, _, err := manager.RunSync(
		ctx, "agent-b", 0, "run as B child", "b-child", "", "delegate", "chat",
	); err != nil {
		t.Fatalf("B spawn failed after delegation boundary: %v", err)
	}

	scope := TaskScope{TenantID: tenantID, RootAgentID: agentB, RootAgentKey: "agent-b"}
	tasks := manager.ListTasks(scope, "")
	if len(tasks) != 1 {
		t.Fatalf("B task count = %d, want 1", len(tasks))
	}
	if task := tasks[0]; task.Depth != 1 || task.ParentTaskID != "" ||
		task.RootAgentID != agentB || task.RootAgentKey != "agent-b" {
		t.Fatalf("B spawn tree task = %#v", task)
	}
}

func TestRunSyncRedactsDelegationArtifactWorkspace(t *testing.T) {
	physicalOutputs := filepath.Join(t.TempDir(), "collaboration", "delegations", uuid.NewString(), "outputs")
	if err := os.MkdirAll(physicalOutputs, 0750); err != nil {
		t.Fatal(err)
	}
	provider := &recordingSubagentProvider{response: "result from " + physicalOutputs}
	manager := NewSubagentManager(provider, nil, "manager-default", nil, NewRegistry, SubagentConfig{
		MaxConcurrent:       20,
		MaxSpawnDepth:       2,
		MaxChildrenPerAgent: 5,
	})
	ctx := delegationArtifactTestContext()
	ctx = store.WithAgentID(ctx, uuid.New())
	ctx = store.WithAgentContextWindow(ctx, 200_000)
	ctx = store.WithAgentMaxTokens(ctx, 32_000)
	ctx = WithToolWorkspace(ctx, physicalOutputs)
	ctx = WithToolAgentKey(ctx, "parent")
	ctx = tracing.WithTextRedactor(ctx, strings.NewReplacer(physicalOutputs, "outputs").Replace)

	result, _, _, err := manager.RunSync(
		ctx, "parent", 0, "inspect outputs", "workspace", "", "test", "chat",
	)
	if err != nil {
		t.Fatalf("RunSync() error = %v", err)
	}
	if strings.Contains(provider.systemPrompt, physicalOutputs) ||
		!strings.Contains(provider.systemPrompt, "outputs/") {
		t.Fatalf("artifact prompt leaked physical workspace: %s", provider.systemPrompt)
	}
	if strings.Contains(result, physicalOutputs) || !strings.Contains(result, "outputs") {
		t.Fatalf("artifact result leaked physical workspace: %q", result)
	}
}
func (p *recordingSubagentProvider) ChatStream(ctx context.Context, req providers.ChatRequest, _ func(providers.StreamChunk)) (*providers.ChatResponse, error) {
	return p.Chat(ctx, req)
}

func TestRunSyncHonorsPerTaskModelOverride(t *testing.T) {
	provider := &recordingSubagentProvider{}
	manager := NewSubagentManager(provider, nil, "manager-default", nil, NewRegistry, SubagentConfig{
		MaxConcurrent:       4,
		MaxSpawnDepth:       3,
		MaxChildrenPerAgent: 8,
		Model:               "configured-model",
	})

	ctx := subagentTestContext("parent")
	ctx = WithParentModel(ctx, "parent-model")
	// The subagent's internal LLM call is agent-scoped; the guard requires a
	// budget in ctx (propagated from the calling agent via injectContext).
	ctx = store.WithAgentContextWindow(ctx, 200_000)
	ctx = store.WithAgentMaxTokens(ctx, 32_000)

	result, _, _, err := manager.RunSync(ctx, "parent", 0, "test task", "test", "requested-model", "test", "chat")
	if err != nil {
		t.Fatalf("RunSync() error = %v", err)
	}
	if result != "done" {
		t.Fatalf("RunSync() result = %q, want %q", result, "done")
	}
	if provider.model != "requested-model" {
		t.Fatalf("provider model = %q, want per-task override %q", provider.model, "requested-model")
	}
}

func TestRunSyncRetainedCompletedTaskDoesNotConsumeActiveQuota(t *testing.T) {
	provider := &recordingSubagentProvider{}
	manager := NewSubagentManager(provider, nil, "manager-default", nil, NewRegistry, SubagentConfig{
		MaxConcurrent:       1,
		MaxSpawnDepth:       3,
		MaxChildrenPerAgent: 1,
	})

	ctx := subagentTestContext("parent")

	for i := range 2 {
		if _, _, _, err := manager.RunSync(
			ctx, "parent", 0, "test task", "test", "", "test", "chat",
		); err != nil {
			t.Fatalf("RunSync() attempt %d error = %v", i+1, err)
		}
	}

	tasks := manager.ListTasks(subagentScopeFromContext(ctx), "")
	if len(tasks) != 2 {
		t.Fatalf("retained tasks = %d, want 2", len(tasks))
	}
	for _, task := range tasks {
		if task.Status != TaskStatusCompleted {
			t.Fatalf("retained task status = %q, want completed", task.Status)
		}
	}
}

func TestSubagentTaskScopeRejectsOtherRootTree(t *testing.T) {
	tenantID := uuid.New()
	agentA := uuid.New()
	agentB := uuid.New()
	manager := NewSubagentManager(nil, nil, "", nil, nil, SubagentConfig{})
	manager.tasks["running-a"] = &SubagentTask{
		ID: "running-a", Status: TaskStatusRunning, RootAgentID: agentA,
		RootAgentKey: "agent-a", OriginTenantID: tenantID,
	}
	if _, ok := manager.GetTask(TaskScope{
		TenantID: tenantID, RootAgentID: agentB, RootAgentKey: "agent-b",
	}, "running-a"); ok {
		t.Fatal("other root tree read task by ID")
	}
	if manager.CancelTask(TaskScope{
		TenantID: tenantID, RootAgentID: agentB, RootAgentKey: "agent-b",
	}, "running-a") {
		t.Fatal("other root tree cancelled task")
	}
}

// Two chats of one agent share a tenant and a root tree. list/get/wait/cancel
// must stay inside the caller's session: the other chat's task text is not
// enumerable, and cancel id=all must not kill it (#1525).
func TestSpawnControlsStayInsideCallerSession(t *testing.T) {
	tenantID := uuid.New()
	agentID := uuid.New()
	manager := NewSubagentManager(nil, nil, "", nil, nil, SubagentConfig{})
	manager.tasks["task-a"] = &SubagentTask{
		ID: "task-a", Status: TaskStatusRunning, Label: "alpha",
		Task:        "chat A secret resume text that must not leak",
		RootAgentID: agentID, RootAgentKey: "agent", OriginTenantID: tenantID,
		OriginSessionKey: "session-a",
	}
	manager.tasks["task-b"] = &SubagentTask{
		ID: "task-b", Status: TaskStatusRunning, Label: "beta",
		Task:        "chat B work",
		RootAgentID: agentID, RootAgentKey: "agent", OriginTenantID: tenantID,
		OriginSessionKey: "session-b",
	}

	ctxB := store.WithTenantID(context.Background(), tenantID)
	ctxB = store.WithAgentID(ctxB, agentID)
	ctxB = WithToolAgentKey(ctxB, "agent")
	ctxB = WithToolSessionKey(ctxB, "session-b")
	ctxA := store.WithTenantID(context.Background(), tenantID)
	ctxA = store.WithAgentID(ctxA, agentID)
	ctxA = WithToolAgentKey(ctxA, "agent")
	ctxA = WithToolSessionKey(ctxA, "session-a")
	scopeB := subagentScopeFromContext(ctxB)
	scopeA := subagentScopeFromContext(ctxA)

	if _, ok := manager.GetTask(TaskScope{
		TenantID: tenantID, RootAgentID: agentID, RootAgentKey: "agent",
	}, "task-a"); ok {
		t.Fatal("missing session key matched a session-owned task")
	}
	roster := manager.RosterForParent(TaskScope{
		TenantID: tenantID, RootAgentID: agentID, RootAgentKey: "agent",
		Administrative: true,
	})
	if roster.Total != 2 || roster.Active != 2 {
		t.Fatalf("administrative roster = %+v, want both sessions", roster)
	}

	sessionA := "session-a"
	completionID := uuid.New()
	manager.taskStore = sessionGetStore{row: &store.SubagentTaskData{
		BaseModel:  store.BaseModel{ID: completionID},
		SessionKey: &sessionA,
		Status:     TaskStatusCompleted,
		Subject:    "chat A secret resume text that must not leak",
		Metadata:   map[string]any{asyncCompletionKindKey: asyncCompletionKindSubagent},
	}}

	if _, ok := manager.GetTask(scopeB, "task-a"); ok {
		t.Fatal("session B read session A's task by ID")
	}
	for _, task := range manager.ListTasks(scopeB, "") {
		if task.ID == "task-a" || strings.Contains(task.Task, "secret resume") {
			t.Fatalf("session B listed session A's task: %#v", task)
		}
	}
	listed := manager.ListTasks(scopeB, "")
	if len(listed) != 1 || listed[0].ID != "task-b" {
		t.Fatalf("session B list = %#v, want only task-b", listed)
	}

	tool := NewSpawnTool(manager, "agent", 0)
	listResult := tool.Execute(ctxB, map[string]any{"action": "list"})
	if strings.Contains(listResult.ForLLM, "secret resume") || strings.Contains(listResult.ForLLM, "task-a") {
		t.Fatalf("spawn list leaked the other session:\n%s", listResult.ForLLM)
	}
	if !strings.Contains(listResult.ForLLM, "task-b") {
		t.Fatalf("spawn list hid the caller's own task:\n%s", listResult.ForLLM)
	}
	leaked := tool.Execute(ctxB, map[string]any{"action": "get", "completion_id": completionID.String()})
	if leaked == nil || !leaked.IsError || strings.Contains(leaked.ForLLM, "secret resume") {
		t.Fatalf("spawn get leaked the other session: %#v", leaked)
	}
	ownGet := tool.Execute(ctxA, map[string]any{"action": "get", "completion_id": completionID.String()})
	if ownGet == nil || ownGet.IsError || !strings.Contains(ownGet.ForLLM, "secret resume") {
		t.Fatalf("owning session get = %#v", ownGet)
	}

	if _, err := manager.Steer(context.Background(), scopeB, "task-a", "hijack", nil); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("steer across sessions = %v, want not found", err)
	}
	if manager.CancelTask(scopeB, "task-a") {
		t.Fatal("session B cancelled session A's task by ID")
	}
	if !manager.CancelTask(scopeB, "all") {
		t.Fatal("session B cancel id=all did not cancel its own task")
	}
	if manager.tasks["task-a"].Status != TaskStatusRunning {
		t.Fatal("cancel id=all from session B cancelled session A")
	}
	if manager.tasks["task-b"].Status != TaskStatusCancelled {
		t.Fatalf("session B task status = %s, want cancelled", manager.tasks["task-b"].Status)
	}

	waitCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	waited, err := manager.WaitForChildren(waitCtx, scopeB, "", 2)
	if err != nil {
		t.Fatalf("wait in session B blocked on another session: %v", err)
	}
	for _, task := range waited {
		if task.OriginSessionKey != "session-b" {
			t.Fatalf("wait returned %s from session %s", task.ID, task.OriginSessionKey)
		}
	}

	own, ok := manager.GetTask(scopeA, "task-a")
	if !ok || own.Status != TaskStatusRunning {
		t.Fatal("owning session lost its still-running task")
	}
	if !manager.CancelTask(scopeA, "all") {
		t.Fatal("owning session could not cancel its own task")
	}
	if manager.tasks["task-a"].Status != TaskStatusCancelled {
		t.Fatal("owning session cancel id=all left its task running")
	}
}

// sessionGetStore answers only Get. Other store methods are unused here.
type sessionGetStore struct {
	store.SubagentTaskStore
	row *store.SubagentTaskData
}

func (s sessionGetStore) Get(context.Context, uuid.UUID, uuid.UUID) (*store.SubagentTaskData, error) {
	return s.row, nil
}

type mediaSubagentProvider struct {
	calls int
}

func (p *mediaSubagentProvider) Name() string         { return "media-test" }
func (p *mediaSubagentProvider) DefaultModel() string { return "media-test-model" }
func (p *mediaSubagentProvider) Chat(_ context.Context, _ providers.ChatRequest) (*providers.ChatResponse, error) {
	p.calls++
	if p.calls == 1 {
		return &providers.ChatResponse{
			ToolCalls: []providers.ToolCall{{
				ID:        "create-1",
				Name:      "create_test_media",
				Arguments: map[string]any{},
			}},
		}, nil
	}
	return &providers.ChatResponse{Content: "media created", FinishReason: "stop"}, nil
}
func (p *mediaSubagentProvider) ChatStream(ctx context.Context, req providers.ChatRequest, _ func(providers.StreamChunk)) (*providers.ChatResponse, error) {
	return p.Chat(ctx, req)
}

type subagentMediaTool struct{}

func (subagentMediaTool) Name() string               { return "create_test_media" }
func (subagentMediaTool) Description() string        { return "Create test media" }
func (subagentMediaTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (subagentMediaTool) Execute(context.Context, map[string]any) *Result {
	return &Result{
		ForLLM: "created",
		Media: []bus.MediaFile{{
			Path:     "/tmp/subagent-generated.png",
			MimeType: "image/png",
			Filename: "subagent-generated.png",
		}},
	}
}

func TestRunSyncReturnsGeneratedMedia(t *testing.T) {
	provider := &mediaSubagentProvider{}
	manager := newMediaSubagentManager(provider)

	ctx := subagentTestContext("parent")
	result, media, _, err := manager.RunSync(ctx, "parent", 0, "create media", "media", "", "delegate", "chat")
	if err != nil {
		t.Fatalf("RunSync() error = %v", err)
	}
	if result != "media created" {
		t.Fatalf("RunSync() result = %q, want %q", result, "media created")
	}
	if len(media) != 1 || media[0].Path != "/tmp/subagent-generated.png" {
		t.Fatalf("RunSync() media = %#v, want generated media", media)
	}
}

func TestSpawnToolSyncForwardsGeneratedMedia(t *testing.T) {
	provider := &mediaSubagentProvider{}
	tool := NewSpawnTool(newMediaSubagentManager(provider), "parent", 0)
	ctx := subagentTestContext("parent")

	result := tool.Execute(ctx, map[string]any{
		"task": "create media",
		"mode": "sync",
	})

	if result.IsError {
		t.Fatalf("SpawnTool.Execute() error = %s", result.ForLLM)
	}
	if len(result.Media) != 1 || result.Media[0].Path != "/tmp/subagent-generated.png" {
		t.Fatalf("SpawnTool.Execute() media = %#v, want generated media", result.Media)
	}
}

func TestSpawnToolSyncTruncatesMultiByteResultOnRuneBoundary(t *testing.T) {
	// 3-byte runes: byte 500 lands inside a rune (500 % 3 == 2).
	longCJK := strings.Repeat("中文测试", 100)
	provider := &recordingSubagentProvider{response: longCJK}
	manager := NewSubagentManager(provider, nil, "manager-default", nil, NewRegistry, SubagentConfig{
		MaxConcurrent:       4,
		MaxSpawnDepth:       3,
		MaxChildrenPerAgent: 8,
	})
	tool := NewSpawnTool(manager, "parent", 0)
	ctx := subagentTestContext("parent")

	result := tool.Execute(ctx, map[string]any{
		"task":  "summarize",
		"label": "cjk-sync",
		"mode":  "sync",
	})
	if result.IsError {
		t.Fatalf("SpawnTool.Execute() error = %s", result.ForLLM)
	}
	if !utf8.ValidString(result.ForUser) {
		t.Fatalf("ForUser contains invalid UTF-8 after truncation: %q", result.ForUser)
	}
	if !strings.HasSuffix(result.ForUser, "...") {
		t.Fatalf("ForUser = %q, want ellipsis suffix", result.ForUser)
	}
}

func subagentTestContext(rootKey string) context.Context {
	ctx := store.WithTenantID(context.Background(), uuid.New())
	ctx = store.WithAgentID(ctx, uuid.New())
	ctx = store.WithAgentContextWindow(ctx, 200_000)
	ctx = store.WithAgentMaxTokens(ctx, 32_000)
	return WithToolAgentKey(ctx, rootKey)
}

func newMediaSubagentManager(provider providers.Provider) *SubagentManager {
	return NewSubagentManager(provider, nil, "media-test-model", nil, func() *Registry {
		registry := NewRegistry()
		registry.Register(subagentMediaTool{})
		return registry
	}, SubagentConfig{
		MaxConcurrent:       4,
		MaxSpawnDepth:       3,
		MaxChildrenPerAgent: 8,
	})
}
