package channels

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// failedStartTestChannel mirrors the Telegram channel's shape for the Reload
// hang regression: it owns a persistent PendingHistory, Start() fails before
// it would have reached StartFlusher(), and Stop() unconditionally calls
// StopFlusher() — exactly what telegram.Channel.Stop does.
type failedStartTestChannel struct {
	base       *BaseChannel
	history    *PendingHistory
	startCalls atomic.Int32
	stopCalls  atomic.Int32
}

func newFailedStartTestChannel(name string) *failedStartTestChannel {
	b := NewBaseChannel(name, bus.New(), nil)
	b.SetType(TypeTelegram)
	return &failedStartTestChannel{
		base:    b,
		history: NewPersistentHistory(name, noopPendingStore{}, uuid.Nil),
	}
}

func (c *failedStartTestChannel) Name() string                                    { return c.base.Name() }
func (c *failedStartTestChannel) Type() string                                    { return c.base.Type() }
func (c *failedStartTestChannel) IsRunning() bool                                 { return c.base.IsRunning() }
func (c *failedStartTestChannel) IsAllowed(senderID string) bool                  { return c.base.IsAllowed(senderID) }
func (c *failedStartTestChannel) Send(context.Context, bus.OutboundMessage) error { return nil }
func (c *failedStartTestChannel) SetType(t string)                                { c.base.SetType(t) }
func (c *failedStartTestChannel) HealthSnapshot() ChannelHealth                   { return c.base.HealthSnapshot() }
func (c *failedStartTestChannel) MarkFailed(summary, detail string, kind ChannelFailureKind, retryable bool) {
	c.base.MarkFailed(summary, detail, kind, retryable)
}

func (c *failedStartTestChannel) Start(context.Context) error {
	c.startCalls.Add(1)
	// Fails before StartFlusher would run — like Telegram's getMe/long-poll
	// setup failing on a dead network.
	return errors.New("validate telegram bot: dial tcp: i/o timeout")
}

func (c *failedStartTestChannel) Stop(context.Context) error {
	c.stopCalls.Add(1)
	c.base.MarkStopped("Stopped")
	c.history.StopFlusher()
	return nil
}

// listAllEnabledStore serves a fixed instance list to Reload.
type listAllEnabledStore struct {
	store.ChannelInstanceStore
	instances []store.ChannelInstanceData
	err       error
}

func (s *listAllEnabledStore) ListAllEnabled(context.Context) ([]store.ChannelInstanceData, error) {
	return s.instances, s.err
}

// TestReload_ChannelWithFailedStartDoesNotBlock: the first Reload loads a
// channel whose Start() fails; the second Reload must still Stop() it and
// finish (log "channel instances reloaded") instead of hanging on the loader
// mutex forever. In production this left every later channel save queued
// behind a Reload that never returned.
func TestReload_ChannelWithFailedStartDoesNotBlock(t *testing.T) {
	msgBus := bus.New()
	mgr := NewManager(msgBus)
	st := &listAllEnabledStore{instances: []store.ChannelInstanceData{{
		BaseModel:   store.BaseModel{ID: uuid.New()},
		Name:        "telegram-dead",
		ChannelType: TypeTelegram,
		Enabled:     true,
	}}}
	loader := NewInstanceLoader(st, nil, mgr, msgBus, nil)

	var channels []*failedStartTestChannel
	loader.RegisterFactory(TypeTelegram, func(name string, _ json.RawMessage, _ json.RawMessage, _ *bus.MessageBus, _ store.PairingStore) (Channel, error) {
		ch := newFailedStartTestChannel(name)
		channels = append(channels, ch)
		return ch, nil
	})

	ctx := context.Background()

	// First reload: channel is registered and its Start fails.
	loader.Reload(ctx)
	if len(channels) != 1 {
		t.Fatalf("expected 1 channel after first reload, got %d", len(channels))
	}
	if got := mgr.GetStatus()["telegram-dead"].(ChannelHealth); got.State != ChannelHealthStateFailed {
		t.Fatalf("expected failed health after start error, got %q", got.State)
	}

	// Second reload (any channel save in the dashboard triggers one): must
	// Stop() the failed channel and come back.
	done := make(chan struct{})
	go func() {
		loader.Reload(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Reload did not return within 5s — Stop() of a channel that never started is blocking the loader mutex")
	}

	if channels[0].stopCalls.Load() != 1 {
		t.Fatalf("expected first channel to be stopped once, got %d", channels[0].stopCalls.Load())
	}
	if len(channels) != 2 {
		t.Fatalf("expected the channel to be re-created on second reload, got %d channels", len(channels))
	}

	// The mutex must be free again for later reloads.
	if names := loader.LoadedNames(); len(names) != 1 {
		t.Fatalf("expected 1 loaded name after reload, got %v", names)
	}
}

// reloadFixture runs a loader over a store whose rows the test edits, and
// records every channel the factory creates, by channel name.
type reloadFixture struct {
	store   *listAllEnabledStore
	mgr     *Manager
	loader  *InstanceLoader
	created map[string][]*timeoutTestChannel
}

// newReloadFixture loads one running channel per name.
func newReloadFixture(t *testing.T, names ...string) *reloadFixture {
	t.Helper()
	msgBus := bus.New()
	f := &reloadFixture{
		store:   &listAllEnabledStore{},
		mgr:     NewManager(msgBus),
		created: make(map[string][]*timeoutTestChannel),
	}
	for _, name := range names {
		f.store.instances = append(f.store.instances, reloadTestInstance(name))
	}
	f.loader = NewInstanceLoader(f.store, nil, f.mgr, msgBus, nil)
	f.loader.RegisterFactory(TypeTelegram, func(name string, _ json.RawMessage, _ json.RawMessage, _ *bus.MessageBus, _ store.PairingStore) (Channel, error) {
		ch := newTimeoutTestChannel(name, TypeTelegram, false)
		f.created[name] = append(f.created[name], ch)
		return ch, nil
	})
	f.loader.Reload(context.Background())
	for _, name := range names {
		if ch, ok := f.mgr.GetChannel(name); !ok || !ch.IsRunning() {
			t.Fatalf("channel %q is not running after the first load", name)
		}
	}
	return f
}

func reloadTestInstance(name string) store.ChannelInstanceData {
	return store.ChannelInstanceData{
		BaseModel:   store.BaseModel{ID: uuid.New(), UpdatedAt: time.Now()},
		Name:        name,
		ChannelType: TypeTelegram,
		Enabled:     true,
	}
}

// touch marks a row as edited.
func (f *reloadFixture) touch(i int) {
	f.store.instances[i].UpdatedAt = f.store.instances[i].UpdatedAt.Add(time.Second)
}

// assertUntouched checks that the channel's first object is still the
// registered one and was never stopped.
func (f *reloadFixture) assertUntouched(t *testing.T, name string) {
	t.Helper()
	first := f.created[name][0]
	if got := first.stopCalls.Load(); got != 0 {
		t.Errorf("channel %q was stopped %d times, want 0", name, got)
	}
	if ch, ok := f.mgr.GetChannel(name); !ok || ch != Channel(first) {
		t.Errorf("channel %q was replaced or unregistered", name)
	}
	if got := len(f.created[name]); got != 1 {
		t.Errorf("channel %q was created %d times, want 1", name, got)
	}
}

// assertRestarted checks that the first object was stopped once and a second,
// running one took its place.
func (f *reloadFixture) assertRestarted(t *testing.T, name string) {
	t.Helper()
	if got := f.created[name][0].stopCalls.Load(); got != 1 {
		t.Errorf("channel %q was stopped %d times, want 1", name, got)
	}
	if got := len(f.created[name]); got != 2 {
		t.Fatalf("channel %q was created %d times, want 2", name, got)
	}
	if ch, ok := f.mgr.GetChannel(name); !ok || ch != Channel(f.created[name][1]) || !ch.IsRunning() {
		t.Errorf("channel %q was not replaced by a running channel", name)
	}
}

func TestReload_UpdateRestartsOnlyThatChannel(t *testing.T) {
	f := newReloadFixture(t, "a", "b")
	f.touch(1)
	f.loader.Reload(context.Background())
	f.assertUntouched(t, "a")
	f.assertRestarted(t, "b")

	// The new version is recorded, so the next reload leaves it alone.
	f.loader.Reload(context.Background())
	if got := len(f.created["b"]); got != 2 {
		t.Errorf("channel \"b\" was created %d times, want 2", got)
	}
}

func TestReload_RemoveStopsOnlyThatChannel(t *testing.T) {
	f := newReloadFixture(t, "a", "b")
	b := f.store.instances[1]

	// A deleted and a disabled instance both leave the enabled list.
	f.store.instances = f.store.instances[:1]
	f.loader.Reload(context.Background())
	f.assertUntouched(t, "a")
	if got := f.created["b"][0].stopCalls.Load(); got != 1 {
		t.Errorf("removed channel was stopped %d times, want 1", got)
	}
	if _, ok := f.mgr.GetChannel("b"); ok {
		t.Error("removed channel is still registered")
	}
	if _, ok := f.loader.LoadedNames()["b"]; ok {
		t.Error("removed channel is still tracked by the loader")
	}

	// Enabled again.
	f.store.instances = append(f.store.instances, b)
	f.loader.Reload(context.Background())
	f.assertUntouched(t, "a")
	f.assertRestarted(t, "b")
}

func TestReload_NoChangeKeepsChannelsRunning(t *testing.T) {
	f := newReloadFixture(t, "a", "b")
	f.loader.Reload(context.Background())
	f.assertUntouched(t, "a")
	f.assertUntouched(t, "b")
}

func TestReload_StoreErrorKeepsChannelsRunning(t *testing.T) {
	f := newReloadFixture(t, "a", "b")
	f.store.err = errors.New("connection refused")
	f.loader.Reload(context.Background())
	f.assertUntouched(t, "a")
	f.assertUntouched(t, "b")
}

func TestReload_RetriesUnchangedChannelThatIsDown(t *testing.T) {
	tests := map[string]func(*BaseChannel){
		"not running": func(b *BaseChannel) { b.SetRunning(false) },
		// SetRunning keeps a failed state, so a channel can be both.
		"failed but running": func(b *BaseChannel) {
			b.MarkFailed("", "", ChannelFailureKindNetwork, true)
			b.SetRunning(true)
		},
	}
	for name, breakB := range tests {
		t.Run(name, func(t *testing.T) {
			f := newReloadFixture(t, "a", "b")
			breakB(f.created["b"][0].base)
			f.loader.Reload(context.Background())
			f.assertUntouched(t, "a")
			f.assertRestarted(t, "b")
		})
	}
}

// A Start that outlives the timeout can still mark its channel healthy after the
// loader stopped it. The next reload must replace that channel.
func TestReload_RetriesChannelWhoseStartTimedOut(t *testing.T) {
	f := newReloadFixture(t, "a")
	withShortReloadTimeout(t, 50*time.Millisecond)
	var slow []*timeoutTestChannel
	f.loader.RegisterFactory(TypeSlack, func(name string, _ json.RawMessage, _ json.RawMessage, _ *bus.MessageBus, _ store.PairingStore) (Channel, error) {
		ch := newTimeoutTestChannel(name, TypeSlack, len(slow) == 0)
		slow = append(slow, ch)
		return ch, nil
	})
	inst := reloadTestInstance("b")
	inst.ChannelType = TypeSlack
	f.store.instances = append(f.store.instances, inst)

	f.loader.Reload(context.Background())
	close(slow[0].release)
	<-slow[0].startReturn
	slow[0].base.MarkHealthy("Connected")

	f.loader.Reload(context.Background())
	if len(slow) != 2 {
		t.Fatalf("channel was created %d times, want 2", len(slow))
	}
	if ch, ok := f.mgr.GetChannel("b"); !ok || ch != Channel(slow[1]) || !ch.IsRunning() {
		t.Error("timed-out channel was not replaced by a running one")
	}
	f.assertUntouched(t, "a")
}

// A channel with missing credentials is tracked but never registered.
func TestReload_RetriesUnregisteredChannel(t *testing.T) {
	f := newReloadFixture(t, "a", "b")
	calls := 0
	f.loader.RegisterFactory(TypeSlack, func(string, json.RawMessage, json.RawMessage, *bus.MessageBus, store.PairingStore) (Channel, error) {
		calls++
		return nil, nil
	})
	inst := reloadTestInstance("c")
	inst.ChannelType = TypeSlack
	f.store.instances = append(f.store.instances, inst)

	f.loader.Reload(context.Background())
	f.loader.Reload(context.Background())
	if calls != 2 {
		t.Errorf("factory was called %d times, want 2", calls)
	}
	f.assertUntouched(t, "a")
	f.assertUntouched(t, "b")
}

// A degraded channel is still running, for example a WhatsApp channel that waits
// for its QR scan.
func TestReload_KeepsDegradedChannel(t *testing.T) {
	f := newReloadFixture(t, "a")
	f.created["a"][0].base.MarkDegraded("Awaiting QR scan", "", ChannelFailureKindAuth, false)
	f.loader.Reload(context.Background())
	f.assertUntouched(t, "a")
}

func TestReload_SwappedNames(t *testing.T) {
	f := newReloadFixture(t, "a", "b", "c")
	rows := f.store.instances
	rows[0].Name, rows[1].Name = rows[1].Name, rows[0].Name
	f.touch(0)
	f.touch(1)
	f.loader.Reload(context.Background())
	f.assertRestarted(t, "a")
	f.assertRestarted(t, "b")
	f.assertUntouched(t, "c")
	if f.loader.loadedIDs["b"] != rows[0].ID || f.loader.loadedIDs["a"] != rows[1].ID {
		t.Error("loader still maps the names to the old instances")
	}
}

// Two tenants may use the same channel name. An edit of either row must reload
// the name, also when the other row is the one the manager holds.
func TestReload_SameNameInTwoTenants(t *testing.T) {
	f := newReloadFixture(t, "a", "dup", "dup")
	f.loader.Reload(context.Background())
	if got := len(f.created["dup"]); got != 2 {
		t.Fatalf("unchanged rows were loaded again: %d channels, want 2", got)
	}

	f.touch(1)
	f.loader.Reload(context.Background())
	if got := len(f.created["dup"]); got != 4 {
		t.Errorf("created %d channels after an edit, want 4", got)
	}
	f.assertUntouched(t, "a")
}

// Two tenants use the same name and the second row cannot be built, so the
// manager holds the first row's channel. The second row must still be retried,
// and the channel must stop when its own row goes away.
func TestReload_SameNameWhenOneFailsToLoad(t *testing.T) {
	f := newReloadFixture(t, "a", "dup")
	calls := 0
	f.loader.RegisterFactory(TypeSlack, func(string, json.RawMessage, json.RawMessage, *bus.MessageBus, store.PairingStore) (Channel, error) {
		calls++
		return nil, errors.New("invalid token")
	})
	broken := reloadTestInstance("dup")
	broken.ChannelType = TypeSlack
	f.store.instances = append(f.store.instances, broken)

	f.loader.Reload(context.Background())
	f.loader.Reload(context.Background())
	if calls != 2 {
		t.Errorf("factory of the broken row was called %d times, want 2", calls)
	}

	// Disable the row whose channel is running.
	running := f.created["dup"][len(f.created["dup"])-1]
	if !running.IsRunning() {
		t.Fatal("channel of the working row is not running")
	}
	f.store.instances = []store.ChannelInstanceData{f.store.instances[0], broken}
	f.loader.Reload(context.Background())
	if got := running.stopCalls.Load(); got != 1 {
		t.Errorf("channel of the disabled row was stopped %d times, want 1", got)
	}
	if _, ok := f.mgr.GetChannel("dup"); ok {
		t.Error("channel of the disabled row is still registered")
	}
	f.assertUntouched(t, "a")
}
