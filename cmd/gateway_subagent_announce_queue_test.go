package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/agent"
	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/scheduler"
	"github.com/nextlevelbuilder/goclaw/internal/store"
	"github.com/nextlevelbuilder/goclaw/internal/tools"
)

type recordingGatewayTaskStore struct {
	metadata chan map[string]any
}

func (*recordingGatewayTaskStore) Create(context.Context, *store.SubagentTaskData) error {
	return nil
}
func (*recordingGatewayTaskStore) Get(context.Context, uuid.UUID, uuid.UUID) (*store.SubagentTaskData, error) {
	return nil, nil
}
func (*recordingGatewayTaskStore) UpdateStatus(context.Context, uuid.UUID, uuid.UUID, string, *string, int, int64, int64) error {
	return nil
}
func (*recordingGatewayTaskStore) ListDelegationsByChat(context.Context, uuid.UUID, string) ([]store.SubagentTaskData, error) {
	return nil, nil
}
func (*recordingGatewayTaskStore) ListByParent(context.Context, uuid.UUID, string) ([]store.SubagentTaskData, error) {
	return nil, nil
}
func (*recordingGatewayTaskStore) ListBySession(context.Context, uuid.UUID, string) ([]store.SubagentTaskData, error) {
	return nil, nil
}
func (*recordingGatewayTaskStore) Archive(context.Context, uuid.UUID, time.Duration, int) (int64, error) {
	return 0, nil
}
func (s *recordingGatewayTaskStore) UpdateMetadata(_ context.Context, _ uuid.UUID, _ uuid.UUID, metadata map[string]any) error {
	s.metadata <- metadata
	return nil
}

func TestSubagentBatchAnnouncementDoesNotBlockOnFullInboundBus(t *testing.T) {
	messageBus := bus.New()
	for range 1000 {
		messageBus.PublishInbound(bus.InboundMessage{Content: "fill"})
	}
	manager := tools.NewSubagentManager(nil, nil, "", messageBus, nil, tools.SubagentConfig{})
	taskStore := &recordingGatewayTaskStore{metadata: make(chan map[string]any, 1)}
	manager.SetTaskStore(taskStore)
	callback := makeDelegateAnnounceCallback(manager, messageBus)
	completionID := uuid.New()

	done := make(chan struct{})
	go func() {
		callback(
			"session-1",
			[]tools.AnnounceQueueItem{{
				SubagentID:       "task-1",
				CompletionID:     completionID,
				DurablyPersisted: true,
				Label:            "probe",
				Status:           tools.TaskStatusCompleted,
				Result:           "done",
			}},
			tools.AnnounceMetadata{
				OriginChatID:     "chat-1",
				OriginSessionKey: "session-1",
				OriginTenantID:   uuid.New(),
				RootAgentID:      uuid.New(),
				ParentAgent:      "root",
			},
		)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("batched subagent announcement blocked on a full inbound bus")
	}
	select {
	case metadata := <-taskStore.metadata:
		if metadata["announcement_status"] != "undelivered" {
			t.Fatalf("announcement metadata = %#v, want undelivered", metadata)
		}
	case <-time.After(time.Second):
		t.Fatal("batched missed announcement was not recorded after bus saturation")
	}
}

func TestProcessSubagentAnnounceLoop_ExternalFailurePublishesSafeError(t *testing.T) {
	const secret = "sk-live-SECRETVALUE"
	runErr := errors.New(`iter 0 think: llm call: HTTP 429: openai-codex: {"type":"usage_limit_reached","api_key":"` + secret + `"}`)

	msgBus := bus.New()
	sched := scheduler.NewScheduler(
		scheduler.DefaultLanes(),
		scheduler.QueueConfig{
			Mode:          scheduler.QueueModeQueue,
			Cap:           4,
			Drop:          scheduler.DropOld,
			MaxConcurrent: 1,
		},
		func(context.Context, agent.RunRequest) (*agent.RunResult, error) {
			return nil, runErr
		},
	)
	defer sched.Stop()

	subagentMgr := tools.NewSubagentManager(nil, nil, "", nil, nil, tools.SubagentConfig{})
	key := "announce-failure-" + t.Name()
	if !enqueueSubagentAnnounce(key, subagentAnnounceEntry{
		Label:   "lookup",
		Status:  "failed",
		Content: "nope",
	}) {
		t.Fatal("expected this caller to own the announce batch")
	}

	processSubagentAnnounceLoop(context.Background(), subagentAnnounceRouting{
		QueueKey:        key,
		SessionKey:      "agent:lead:telegram-main:direct:chat-1",
		OrigChannel:     "telegram-main",
		OrigChannelType: channels.TypeTelegram,
		OrigChatID:      "chat-1",
		OrigPeerKind:    "direct",
		ParentAgent:     "lead",
	}, tools.SubagentRoster{}, subagentMgr, sched, msgBus, &config.Config{}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, ok := msgBus.SubscribeOutbound(ctx)
	if !ok {
		t.Fatal("expected outbound error from failed subagent announce")
	}
	const want = "⚠️ API rate limit reached. Please try again later."
	if got.Content != want {
		t.Fatalf("outbound content = %q, want %q", got.Content, want)
	}
	for _, leak := range []string{secret, "usage_limit_reached", "api_key", "openai-codex"} {
		if strings.Contains(got.Content, leak) {
			t.Fatalf("outbound leaked %q in %q", leak, got.Content)
		}
	}
	if got.Channel != "telegram-main" || got.ChatID != "chat-1" {
		t.Fatalf("outbound route = %s/%s, want telegram-main/chat-1", got.Channel, got.ChatID)
	}
}
