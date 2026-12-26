package channels

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type scriptedChannel struct {
	*BaseChannel
	startFn    func(ctx context.Context, attempt int32) error
	startCalls atomic.Int32
	stopCalls  atomic.Int32
}

func newScriptedChannel(name, channelType string, startFn func(ctx context.Context, attempt int32) error) *scriptedChannel {
	base := NewBaseChannel(name, bus.New(), nil)
	base.SetType(channelType)
	return &scriptedChannel{
		BaseChannel: base,
		startFn:     startFn,
	}
}

func (c *scriptedChannel) Start(ctx context.Context) error {
	attempt := c.startCalls.Add(1)
	if c.startFn != nil {
		if err := c.startFn(ctx, attempt); err != nil {
			return err
		}
	}
	c.MarkHealthy("Connected")
	return nil
}

func (c *scriptedChannel) Stop(context.Context) error {
	c.stopCalls.Add(1)
	c.MarkStopped("Stopped")
	return nil
}

func (c *scriptedChannel) Send(context.Context, bus.OutboundMessage) error { return nil }

type mutableInstanceStore struct {
	store.ChannelInstanceStore
	mu   sync.RWMutex
	inst *store.ChannelInstanceData
	err  error
}

func (s *mutableInstanceStore) Get(context.Context, uuid.UUID) (*store.ChannelInstanceData, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.err != nil {
		return nil, s.err
	}
	if s.inst == nil {
		return nil, sql.ErrNoRows
	}
	cp := *s.inst
	return &cp, nil
}

func (s *mutableInstanceStore) ListAllEnabled(context.Context) ([]store.ChannelInstanceData, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.inst == nil || !s.inst.Enabled {
		return nil, nil
	}
	return []store.ChannelInstanceData{*s.inst}, nil
}

func (s *mutableInstanceStore) set(inst *store.ChannelInstanceData, err error) {
	s.mu.Lock()
	s.inst = inst
	s.err = err
	s.mu.Unlock()
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, desc)
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(orig) })
	return &buf
}

func TestStartAll_LogsAllChannelsStartedOnlyWhenAllSucceed(t *testing.T) {
	t.Run("all succeed logs all channels started", func(t *testing.T) {
		buf := captureLogs(t)
		mgr := NewManager(bus.New())
		mgr.SetReconnectConfig(ReconnectConfig{Enabled: false})
		mgr.RegisterChannel("tg-ok", newScriptedChannel("tg-ok", TypeTelegram, nil))

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := mgr.StartAll(ctx); err != nil {
			t.Fatalf("StartAll: %v", err)
		}
		defer mgr.StopAll(context.Background())

		logs := buf.String()
		if !strings.Contains(logs, `msg="all channels started"`) {
			t.Fatalf("expected 'all channels started' log, got:\n%s", logs)
		}
		if strings.Contains(logs, `msg="channels started with failures"`) {
			t.Fatalf("unexpected failure summary log, got:\n%s", logs)
		}
	})

	t.Run("partial failure logs channels started with failures", func(t *testing.T) {
		buf := captureLogs(t)
		mgr := NewManager(bus.New())
		mgr.SetReconnectConfig(ReconnectConfig{
			Enabled:       true,
			InitialDelay:  10 * time.Second,
			MaxDelay:      30 * time.Second,
			BackoffFactor: 2.0,
		})
		mgr.RegisterChannel("tg-ok", newScriptedChannel("tg-ok", TypeTelegram, nil))
		mgr.RegisterChannel("tg-timeout", newScriptedChannel("tg-timeout", TypeTelegram, func(context.Context, int32) error {
			return errors.New("validate telegram bot: proxyconnect tcp: dial tcp 100.64.0.1:443: i/o timeout")
		}))
		mgr.RegisterChannel("tg-auth", newScriptedChannel("tg-auth", TypeTelegram, func(context.Context, int32) error {
			return errors.New(`validate telegram bot: telego: getMe: api: 401 "Unauthorized"`)
		}))

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := mgr.StartAll(ctx); err != nil {
			t.Fatalf("StartAll: %v", err)
		}
		defer mgr.StopAll(context.Background())

		logs := buf.String()
		if strings.Contains(logs, `msg="all channels started"`) {
			t.Fatalf("must not log 'all channels started' when channels failed, got:\n%s", logs)
		}
		if !strings.Contains(logs, `msg="channels started with failures"`) {
			t.Fatalf("expected 'channels started with failures' log, got:\n%s", logs)
		}
		for _, want := range []string{"started=1", "failed=2", "total=3", "retrying=1"} {
			if !strings.Contains(logs, want) {
				t.Fatalf("expected %q in startup summary log, got:\n%s", want, logs)
			}
		}
	})
}

func TestManager_AutoReconnectRecoversAfterTransientStartupFailure(t *testing.T) {
	mgr := NewManager(bus.New())
	mgr.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  20 * time.Millisecond,
		MaxDelay:      40 * time.Millisecond,
		BackoffFactor: 2.0,
	})

	ch := newScriptedChannel("telegram-proxy", TypeTelegram, func(_ context.Context, attempt int32) error {
		if attempt <= 2 {
			return errors.New("validate telegram bot: proxyconnect tcp: dial tcp 100.64.0.1:443: i/o timeout")
		}
		return nil
	})
	mgr.RegisterChannel("telegram-proxy", ch)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer mgr.StopAll(context.Background())

	waitForCondition(t, 2*time.Second, "channel recovers to healthy", func() bool {
		h, ok := mgr.GetChannelHealth("telegram-proxy")
		return ok && h.State == ChannelHealthStateHealthy && h.Running
	})

	h, ok := mgr.GetChannelHealth("telegram-proxy")
	if !ok {
		t.Fatal("expected health entry")
	}
	if ch.startCalls.Load() != 3 {
		t.Fatalf("startCalls = %d, want 3", ch.startCalls.Load())
	}
	if h.ConsecutiveFailures != 0 {
		t.Fatalf("consecutive_failures = %d, want 0", h.ConsecutiveFailures)
	}
	if h.FailureCount != 2 {
		t.Fatalf("failure_count = %d, want 2", h.FailureCount)
	}
	if h.FailureKind != "" {
		t.Fatalf("failure_kind = %q, want empty", h.FailureKind)
	}
	if h.Remediation != nil {
		t.Fatalf("remediation = %+v, want nil", h.Remediation)
	}
	if h.NextRetryAt != nil {
		t.Fatalf("next_retry_at = %v, want nil after recovery", h.NextRetryAt)
	}
	if h.ReconnectAttempt != 0 {
		t.Fatalf("reconnect_attempt = %d, want 0 after recovery", h.ReconnectAttempt)
	}
}

func TestManager_DoesNotRetryNonRetryableAuthFailure(t *testing.T) {
	mgr := NewManager(bus.New())
	mgr.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  15 * time.Millisecond,
		MaxDelay:      30 * time.Millisecond,
		BackoffFactor: 2.0,
	})

	ch := newScriptedChannel("telegram-auth", TypeTelegram, func(context.Context, int32) error {
		return errors.New(`validate telegram bot: telego: getMe: api: 401 "Unauthorized"`)
	})
	mgr.RegisterChannel("telegram-auth", ch)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer mgr.StopAll(context.Background())

	time.Sleep(100 * time.Millisecond)

	if got := ch.startCalls.Load(); got != 1 {
		t.Fatalf("non-retryable auth error should not retry: startCalls = %d, want 1", got)
	}
	h, _ := mgr.GetChannelHealth("telegram-auth")
	if h.NextRetryAt != nil {
		t.Fatalf("expected no scheduled retry for auth failure, got %v", h.NextRetryAt)
	}
}

func TestManager_ReconnectRespectsMaxAttempts(t *testing.T) {
	mgr := NewManager(bus.New())
	mgr.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  15 * time.Millisecond,
		MaxDelay:      20 * time.Millisecond,
		BackoffFactor: 1.5,
		MaxAttempts:   2,
	})

	ch := newScriptedChannel("telegram-cap", TypeTelegram, func(context.Context, int32) error {
		return errors.New("dial tcp 100.64.0.1:443: i/o timeout")
	})
	mgr.RegisterChannel("telegram-cap", ch)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer mgr.StopAll(context.Background())

	// 1 initial StartAll attempt + 2 background retries = 3 total.
	waitForCondition(t, 2*time.Second, "max attempts reached and loop exits", func() bool {
		mgr.mu.RLock()
		_, active := mgr.reconnectors["telegram-cap"]
		mgr.mu.RUnlock()
		return !active && ch.startCalls.Load() == 3
	})

	time.Sleep(80 * time.Millisecond)
	if got := ch.startCalls.Load(); got != 3 {
		t.Fatalf("startCalls = %d, want 3 (1 initial + 2 retries)", got)
	}
	h, _ := mgr.GetChannelHealth("telegram-cap")
	if h.State != ChannelHealthStateFailed {
		t.Fatalf("state = %q, want failed", h.State)
	}
	if h.NextRetryAt != nil {
		t.Fatalf("next_retry_at = %v, want nil after exhausting max attempts", h.NextRetryAt)
	}
}

func TestManager_ReconnectDisabledByConfig(t *testing.T) {
	disabled := false
	mgr := NewManager(bus.New())
	mgr.SetReconnectConfig(ReconnectConfigFromConfig(&config.ChannelReconnectConfig{
		Enabled:         &disabled,
		InitialDelaySec: 1,
	}))

	ch := newScriptedChannel("telegram-noretry", TypeTelegram, func(context.Context, int32) error {
		return errors.New("dial tcp 100.64.0.1:443: i/o timeout")
	})
	mgr.RegisterChannel("telegram-noretry", ch)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer mgr.StopAll(context.Background())

	time.Sleep(80 * time.Millisecond)
	if got := ch.startCalls.Load(); got != 1 {
		t.Fatalf("startCalls = %d, want 1 when reconnect disabled", got)
	}
}

func TestComputeReconnectBackoff_LargeAttemptDoesNotOverflow(t *testing.T) {
	base := 5 * time.Second
	maxDelay := 5 * time.Minute

	for _, attempt := range []int{0, 1, 5, 33, 64, 100, 1000} {
		d := computeReconnectBackoff(base, maxDelay, 2.0, attempt)
		if d <= 0 {
			t.Fatalf("attempt %d: got non-positive delay %v", attempt, d)
		}
		maxWithJitter := maxDelay + maxDelay/5
		if d > maxWithJitter {
			t.Fatalf("attempt %d: delay %v exceeded cap+jitter %v", attempt, d, maxWithJitter)
		}
		if attempt >= 33 {
			minWithJitter := maxDelay - maxDelay/5
			if d < minWithJitter {
				t.Fatalf("attempt %d: expected capped delay >= %v, got %v", attempt, minWithJitter, d)
			}
		}
	}
}

func TestManager_RuntimeFailureTriggersAutoReconnect(t *testing.T) {
	mgr := NewManager(bus.New())
	mgr.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  15 * time.Millisecond,
		MaxDelay:      30 * time.Millisecond,
		BackoffFactor: 2.0,
	})

	ch := newScriptedChannel("telegram-runtime", TypeTelegram, nil)
	mgr.RegisterChannel("telegram-runtime", ch)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer mgr.StopAll(context.Background())

	if ch.startCalls.Load() != 1 {
		t.Fatalf("initial startCalls = %d, want 1", ch.startCalls.Load())
	}

	// Simulate Telegram updates channel closing unexpectedly mid-run.
	ch.MarkFailed("Polling stopped unexpectedly", "Telegram updates channel closed unexpectedly.", ChannelFailureKindNetwork, true)

	waitForCondition(t, 2*time.Second, "runtime failure auto-reconnects", func() bool {
		h, ok := mgr.GetChannelHealth("telegram-runtime")
		return ok && h.State == ChannelHealthStateHealthy && ch.startCalls.Load() >= 2
	})
}

func TestManager_StopAllCancelsInFlightReconnectBackoff(t *testing.T) {
	mgr := NewManager(bus.New())
	mgr.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  30 * time.Second,
		MaxDelay:      60 * time.Second,
		BackoffFactor: 2.0,
	})

	ch := newScriptedChannel("telegram-stop", TypeTelegram, func(context.Context, int32) error {
		return errors.New("dial tcp 100.64.0.1:443: i/o timeout")
	})
	mgr.RegisterChannel("telegram-stop", ch)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}

	// Wait until next_retry_at is populated so the backoff goroutine is definitely sleeping.
	waitForCondition(t, time.Second, "backoff scheduled", func() bool {
		h, ok := mgr.GetChannelHealth("telegram-stop")
		return ok && h.NextRetryAt != nil
	})

	start := time.Now()
	if err := mgr.StopAll(context.Background()); err != nil {
		t.Fatalf("StopAll: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("StopAll took %v; expected immediate cancel of 30s backoff", elapsed)
	}
}

func TestInstanceLoader_ReconnectRebuildsFreshChannelAndStopsOnDelete(t *testing.T) {
	instID := uuid.New()
	st := &mutableInstanceStore{
		inst: &store.ChannelInstanceData{
			BaseModel:   store.BaseModel{ID: instID},
			Name:        "telegram-db",
			ChannelType: TypeTelegram,
			Enabled:     true,
		},
	}

	msgBus := bus.New()
	mgr := NewManager(msgBus)
	mgr.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  20 * time.Millisecond,
		MaxDelay:      40 * time.Millisecond,
		BackoffFactor: 2.0,
	})
	loader := NewInstanceLoader(st, nil, mgr, msgBus, nil)

	var createdCount atomic.Int32
	var shouldFail atomic.Bool
	shouldFail.Store(true)

	loader.RegisterFactory(TypeTelegram, func(name string, _ json.RawMessage, _ json.RawMessage, _ *bus.MessageBus, _ store.PairingStore) (Channel, error) {
		n := createdCount.Add(1)
		// Wrap BaseChannel without exposing SetAgentID so agentStore is not needed.
		ch := newLoaderHealthChannel(name, TypeTelegram)
		if shouldFail.Load() && n < 2 {
			ch.startErr = errors.New("proxyconnect tcp: dial tcp 100.64.0.1:443: i/o timeout")
		}
		return ch, nil
	})

	if err := loader.LoadAll(context.Background()); err != nil {
		t.Fatalf("LoadAll: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer mgr.StopAll(context.Background())

	waitForCondition(t, 2*time.Second, "fresh channel built and healthy", func() bool {
		h, ok := mgr.GetChannelHealth("telegram-db")
		return ok && h.State == ChannelHealthStateHealthy && createdCount.Load() == 2
	})

	// Now test that deleting the DB row stops an active reconnect loop and unregisters the channel.
	st.set(nil, sql.ErrNoRows)
	// Force a retryable failure on a second managed instance.
	delID := uuid.New()
	st2 := &mutableInstanceStore{
		inst: &store.ChannelInstanceData{
			BaseModel:   store.BaseModel{ID: delID},
			Name:        "telegram-deleted",
			ChannelType: TypeTelegram,
			Enabled:     true,
		},
	}
	mgr2 := NewManager(bus.New())
	mgr2.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  20 * time.Millisecond,
		MaxDelay:      40 * time.Millisecond,
		BackoffFactor: 2.0,
	})
	loader2 := NewInstanceLoader(st2, nil, mgr2, bus.New(), nil)
	loader2.RegisterFactory(TypeTelegram, func(name string, _ json.RawMessage, _ json.RawMessage, _ *bus.MessageBus, _ store.PairingStore) (Channel, error) {
		ch := newLoaderHealthChannel(name, TypeTelegram)
		ch.startErr = errors.New("dial tcp 100.64.0.1:443: i/o timeout")
		return ch, nil
	})
	if err := loader2.LoadAll(context.Background()); err != nil {
		t.Fatalf("LoadAll 2: %v", err)
	}
	if err := mgr2.StartAll(ctx); err != nil {
		t.Fatalf("StartAll 2: %v", err)
	}
	defer mgr2.StopAll(context.Background())

	// Delete row from DB while backoff is active.
	st2.set(nil, sql.ErrNoRows)

	waitForCondition(t, 2*time.Second, "deleted channel unregistered and reconnect stopped", func() bool {
		_, exists := mgr2.GetChannel("telegram-deleted")
		mgr2.mu.RLock()
		_, retrying := mgr2.reconnectors["telegram-deleted"]
		mgr2.mu.RUnlock()
		return !exists && !retrying
	})
}

func TestInstanceLoader_ReconnectStopsWhenDisabled(t *testing.T) {
	instID := uuid.New()
	st := &mutableInstanceStore{
		inst: &store.ChannelInstanceData{
			BaseModel:   store.BaseModel{ID: instID},
			Name:        "telegram-disabled",
			ChannelType: TypeTelegram,
			Enabled:     true,
		},
	}

	msgBus := bus.New()
	mgr := NewManager(msgBus)
	mgr.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  20 * time.Millisecond,
		MaxDelay:      40 * time.Millisecond,
		BackoffFactor: 2.0,
	})
	loader := NewInstanceLoader(st, nil, mgr, msgBus, nil)
	loader.RegisterFactory(TypeTelegram, func(name string, _ json.RawMessage, _ json.RawMessage, _ *bus.MessageBus, _ store.PairingStore) (Channel, error) {
		ch := newLoaderHealthChannel(name, TypeTelegram)
		ch.startErr = errors.New("proxyconnect tcp: dial tcp 100.64.0.1:443: i/o timeout")
		return ch, nil
	})

	if err := loader.LoadAll(context.Background()); err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer mgr.StopAll(context.Background())

	// Disable the row in DB while reconnect backoff is active.
	st.set(&store.ChannelInstanceData{
		BaseModel:   store.BaseModel{ID: instID},
		Name:        "telegram-disabled",
		ChannelType: TypeTelegram,
		Enabled:     false,
	}, nil)

	waitForCondition(t, 2*time.Second, "disabled channel unregistered and reconnect stopped", func() bool {
		_, exists := mgr.GetChannel("telegram-disabled")
		mgr.mu.RLock()
		_, retrying := mgr.reconnectors["telegram-disabled"]
		mgr.mu.RUnlock()
		return !exists && !retrying
	})
}

func TestInstanceLoader_ReloadSchedulesReconnectOnStartFailure(t *testing.T) {
	instID := uuid.New()
	st := &mutableInstanceStore{
		inst: &store.ChannelInstanceData{
			BaseModel:   store.BaseModel{ID: instID},
			Name:        "telegram-reload",
			ChannelType: TypeTelegram,
			Enabled:     true,
		},
	}

	msgBus := bus.New()
	mgr := NewManager(msgBus)
	mgr.SetReconnectConfig(ReconnectConfig{
		Enabled:       true,
		InitialDelay:  20 * time.Millisecond,
		MaxDelay:      40 * time.Millisecond,
		BackoffFactor: 2.0,
	})
	loader := NewInstanceLoader(st, nil, mgr, msgBus, nil)

	var attempts atomic.Int32
	loader.RegisterFactory(TypeTelegram, func(name string, _ json.RawMessage, _ json.RawMessage, _ *bus.MessageBus, _ store.PairingStore) (Channel, error) {
		ch := newLoaderHealthChannel(name, TypeTelegram)
		if attempts.Add(1) == 1 {
			ch.startErr = errors.New("proxyconnect tcp: dial tcp 100.64.0.1:443: i/o timeout")
		}
		return ch, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Start manager first so reconnectCtx is initialized (mirrors running gateway).
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatalf("StartAll: %v", err)
	}
	defer mgr.StopAll(context.Background())

	// Trigger Reload with a short-lived context; channel should still recover on Manager's lifecycle context.
	reloadCtx, reloadCancel := context.WithTimeout(context.Background(), 2*time.Second)
	loader.Reload(reloadCtx)
	reloadCancel()

	waitForCondition(t, 2*time.Second, "reloaded channel recovers via auto-reconnect", func() bool {
		h, ok := mgr.GetChannelHealth("telegram-reload")
		return ok && h.State == ChannelHealthStateHealthy && attempts.Load() == 2
	})
}
