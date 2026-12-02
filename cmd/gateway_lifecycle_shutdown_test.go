package cmd

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/agent"
	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/scheduler"
)

func TestRunShutdownSequence_DrainsSchedulerAndConsumerBeforeStoppingChannels(t *testing.T) {
	t.Parallel()

	var (
		mu     sync.Mutex
		events []string
	)
	record := func(evt string) {
		mu.Lock()
		events = append(events, evt)
		mu.Unlock()
	}

	mb := bus.New()
	mgr := channels.NewManager(mb)

	runStarted := make(chan struct{})
	releaseRun := make(chan struct{})

	sched := scheduler.NewScheduler(
		scheduler.DefaultLanes(),
		scheduler.DefaultQueueConfig(),
		func(ctx context.Context, req agent.RunRequest) (*agent.RunResult, error) {
			close(runStarted)
			<-releaseRun
			return &agent.RunResult{Content: "completed reply"}, nil
		},
	)

	rootCtx, cancelRoot := context.WithCancel(context.Background())
	defer cancelRoot()
	inboundCtx, inboundCancel := context.WithCancel(rootCtx)
	consumerDone := make(chan struct{})

	consumerOutCh := sched.Schedule(rootCtx, "main", agent.RunRequest{
		SessionKey: "s1",
		Message:    "hi",
		Channel:    "telegram",
		ChatID:     "chat-1",
	})

	go func() {
		defer close(consumerDone)
		<-inboundCtx.Done()
		outcome := <-consumerOutCh
		mb.PublishOutbound(bus.OutboundMessage{
			Channel: "telegram",
			ChatID:  "chat-1",
			Content: outcome.Result.Content,
		})
		record("consumer.publish")
	}()

	<-runStarted

	done := make(chan struct{})
	go func() {
		defer close(done)
		runShutdownSequence(shutdownHooks{
			broadcastShutdown: func() { record("broadcast") },
			markDraining: func() {
				record("markDraining")
				sched.MarkDraining()
			},
			stopCron:          func() { record("stopCron") },
			stopHeartbeat:     func() { record("stopHeartbeat") },
			stopWebhookWorker: func() { record("stopWebhookWorker") },
			stopScheduler: func() {
				record("stopScheduler")
				sched.Stop()
			},
			stopInboundAndWait: func() {
				inboundCancel()
				<-consumerDone
				record("consumerDrained")
			},
			stopChannels: func() {
				record("stopChannels")
				_ = mgr.StopAll(context.Background())
			},
			closeProviders: func() { record("closeProviders") },
			cancelRoot:     func() { record("cancelRoot"); cancelRoot() },
		})
	}()

	// Unblock active run after shutdown begins.
	time.Sleep(15 * time.Millisecond)
	close(releaseRun)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown sequence timed out")
	}

	want := []string{
		"broadcast",
		"markDraining",
		"stopCron",
		"stopHeartbeat",
		"stopWebhookWorker",
		"stopScheduler",
		"consumer.publish",
		"consumerDrained",
		"stopChannels",
		"closeProviders",
		"cancelRoot",
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("shutdown order = %v, want %v", events, want)
	}
}
