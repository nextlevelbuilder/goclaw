package scheduler

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/nextlevelbuilder/goclaw/internal/agent"
)

func TestSessionQueue_CancelPendingRequestFreesCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		laneMgr := NewLaneManager([]LaneConfig{{Name: LaneMain, Concurrency: 1}})
		defer laneMgr.StopAll()
		releaseCtx, release := context.WithCancel(t.Context())
		defer release()
		cfg := DefaultQueueConfig()
		cfg.DebounceMs = 0
		cfg.Cap = 1
		cfg.Drop = DropNew
		sq := NewSessionQueue("s", LaneMain, cfg, laneMgr, func(_ context.Context, req agent.RunRequest) (*agent.RunResult, error) {
			switch req.RunID {
			case "active":
				<-releaseCtx.Done()
			case "cancelled":
				t.Error("cancelled request reached the worker")
			}
			return &agent.RunResult{}, nil
		})

		active := sq.Enqueue(t.Context(), agent.RunRequest{RunID: "active"})
		ctx, cancel := context.WithCancel(t.Context())
		pending := sq.Enqueue(ctx, agent.RunRequest{RunID: "cancelled"})
		cancel()
		synctest.Wait()
		select {
		case outcome := <-pending:
			if !errors.Is(outcome.Err, context.Canceled) {
				t.Fatalf("cancelled request returned %v, want context.Canceled", outcome.Err)
			}
		default:
			t.Fatal("cancelled request is still waiting on the active run")
		}
		if n := sq.QueueLen(); n != 0 {
			t.Fatalf("queue length after cancellation = %d, want 0", n)
		}

		next := sq.Enqueue(t.Context(), agent.RunRequest{RunID: "next"})
		release()
		for _, outcome := range []<-chan RunOutcome{active, next} {
			if out := <-outcome; out.Err != nil || out.Result == nil {
				t.Errorf("expected healthy request to run, got %+v", out)
			}
		}
	})
}

func TestSessionQueue_CancelledTailDoesNotEvictLiveHead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		laneMgr := NewLaneManager([]LaneConfig{{Name: LaneMain, Concurrency: 1}})
		defer laneMgr.StopAll()
		cfg := DefaultQueueConfig()
		cfg.Cap = 2
		cfg.Drop = DropOld
		sq := NewSessionQueue("s", LaneMain, cfg, laneMgr, func(_ context.Context, req agent.RunRequest) (*agent.RunResult, error) {
			return &agent.RunResult{}, nil
		})

		// The debounce timer keeps both requests queued. Stop the callback
		// to model an enqueue that gets the lock before cancellation cleanup.
		head := sq.Enqueue(t.Context(), agent.RunRequest{RunID: "head"})
		ctx, cancel := context.WithCancel(t.Context())
		tail := sq.Enqueue(ctx, agent.RunRequest{RunID: "tail"})
		sq.mu.Lock()
		sq.queue[1].stopWatchingCancellation()
		sq.mu.Unlock()
		cancel()
		next := sq.Enqueue(t.Context(), agent.RunRequest{RunID: "next"})
		if out := <-tail; !errors.Is(out.Err, context.Canceled) {
			t.Errorf("cancelled tail returned %v", out.Err)
		}
		for _, outcome := range []<-chan RunOutcome{head, next} {
			if out := <-outcome; out.Err != nil || out.Result == nil {
				t.Errorf("expected healthy request to run, got %+v", out)
			}
		}
	})
}

func TestSessionQueue_CancelledRequestDoesNotInterruptActiveRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		laneMgr := NewLaneManager([]LaneConfig{{Name: LaneMain, Concurrency: 1}})
		defer laneMgr.StopAll()
		releaseCtx, release := context.WithCancel(t.Context())
		defer release()
		cfg := DefaultQueueConfig()
		cfg.DebounceMs = 0
		cfg.Mode = QueueModeInterrupt
		sq := NewSessionQueue("s", LaneMain, cfg, laneMgr, func(ctx context.Context, req agent.RunRequest) (*agent.RunResult, error) {
			if req.RunID != "active" {
				t.Errorf("unexpected run %q", req.RunID)
			}
			<-releaseCtx.Done()
			return &agent.RunResult{}, ctx.Err()
		})

		active := sq.Enqueue(t.Context(), agent.RunRequest{RunID: "active"})
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		rejected := sq.Enqueue(ctx, agent.RunRequest{RunID: "cancelled"})
		if out := <-rejected; !errors.Is(out.Err, context.Canceled) {
			t.Errorf("cancelled request returned %v, want context.Canceled", out.Err)
		}
		release()
		if out := <-active; out.Err != nil || out.Result == nil {
			t.Errorf("active run was interrupted, got %+v", out)
		}
	})
}
