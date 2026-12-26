package channels

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/store"
	"github.com/nextlevelbuilder/goclaw/internal/systemmessages"
)

// ChannelStream is the per-run streaming handle stored on RunContext.
// Each channel implementation returns a ChannelStream from CreateStream().
// RunContext owns the stream so concurrent runs in the same group chat
// each get their own stream — no sync.Map collision on chatID.
type ChannelStream interface {
	// Update sends or edits the streaming message with the latest accumulated text.
	Update(ctx context.Context, text string)
	// Stop finalizes the stream (final edit/flush). Called on run.completed.
	Stop(ctx context.Context) error
	// MessageID returns the platform message ID of the streaming message (0 if none).
	// Used to hand the message back to Send() via the channel's placeholder map.
	MessageID() int
}

// RunContext tracks an active agent run for streaming/reaction event forwarding.
type RunContext struct {
	ChannelName          string
	ChatID               string
	MessageID            string            // platform message ID (string to support Feishu "om_xxx", Telegram "12345", etc.)
	Metadata             map[string]string // outbound routing metadata (thread_id, local_key, group_id)
	TenantID             uuid.UUID         // tenant scope for per-tenant TTS
	Streaming            bool              // whether run uses streaming (to avoid double-delivery of block replies)
	BlockReplyEnabled    bool              // whether block.reply delivery is enabled for this run (resolved at RegisterRun time)
	ToolStatusEnabled    bool              // whether tool name shows in streaming preview during tool execution
	ChatBehavior         ResolvedChatBehavior
	Delivery             DeliveryRuntime
	ReasoningDelivery    ResolvedReasoningDelivery
	mu                   sync.Mutex
	ackTimer             *time.Timer
	ackSent              bool
	ackCancelled         bool
	blockReplySent       bool
	blockReplySeen       int
	interimDelivered     int
	lastInterimReply     string
	streamBuffer         string        // accumulated streaming text (chunks are deltas)
	inToolPhase          bool          // true after tool.call, reset on next chunk (new LLM iteration)
	stream               ChannelStream // per-run stream handle (replaces per-chat sync.Map in channel impls)
	thinkingBuffer       string        // accumulated thinking/reasoning text
	hasThinking          bool          // true if any thinking events received this iteration
	thinkingDone         bool          // true after first chunk arrives (reasoning→answer transition complete)
	tagParsePending      string        // raw trailing text withheld because it may be a split <think> tag
	reasoningBubbles     *reasoningBubbleBuffer
	reasoningBubbleTimer *time.Timer

	// Activity indicator state (for ActivityIndicatorChannel, e.g. Bitrix24).
	// Ephemeral "agent is working" indicator driven by agent events + a conditional
	// heartbeat ticker. All fields guarded by mu.
	activityStatus  string        // current platform-native status code (e.g. THINKING)
	lastActivityAt  time.Time     // last time a notify was sent (throttle + heartbeat gate)
	activityStarted bool          // true once the heartbeat ticker is running (start-once guard)
	activityTicker  *time.Ticker  // heartbeat ticker; nil when not running
	activityStop    chan struct{} // closed to stop the heartbeat goroutine
}

// Manager manages all registered channels, handling their lifecycle
// and routing outbound messages to the correct channel.
type Manager struct {
	channels            map[string]Channel
	health              map[string]ChannelHealth
	bus                 *bus.MessageBus
	runs                sync.Map // runID string → *RunContext
	mediaClaims         sync.Map // temp media path → struct{}, in-flight dispatch claims
	dispatchTask        *asyncTask
	drainEnqueueTimeout time.Duration // overrides defaultOutboundDrainEnqueueTimeout when > 0
	mu                  sync.RWMutex
	contactCollector    *store.ContactCollector
	systemMessages      *systemmessages.Resolver

	// Automatic background reconnect and lifecycle state (all guarded by mu).
	reconnectCfg    ReconnectConfig
	restarter       ChannelRestarter
	channelCtx      context.Context
	channelCancel   context.CancelFunc
	reconnectCtx    context.Context
	reconnectCancel context.CancelFunc
	reconnectors    map[string]*channelReconnectState
	starting        map[string]int
	channelGen      map[string]uint64
	reconnectWg     sync.WaitGroup
}

type asyncTask struct {
	cancel context.CancelFunc
	drain  chan struct{}
	done   chan struct{}
	stats  *drainStats
}

type drainStats struct {
	activeSends atomic.Int64
	dropped     atomic.Int64
}

// NewManager creates a new channel manager.
// Channels are registered externally via RegisterChannel.
func NewManager(msgBus *bus.MessageBus) *Manager {
	return &Manager{
		channels:     make(map[string]Channel),
		health:       make(map[string]ChannelHealth),
		bus:          msgBus,
		reconnectCfg: DefaultReconnectConfig(),
		reconnectors: make(map[string]*channelReconnectState),
		starting:     make(map[string]int),
		channelGen:   make(map[string]uint64),
	}
}

// StartAll starts all registered channels and the outbound dispatch loop.
// The dispatcher is always started even when no channels exist yet,
// because channels may be loaded dynamically later via Reload().
func (m *Manager) StartAll(ctx context.Context) error {
	type namedChannel struct {
		name string
		ch   Channel
	}

	m.mu.Lock()

	// Create manager-owned lifecycle contexts derived from ctx so StopAll can
	// cancel background reconnect loops before stopping channels.
	if m.reconnectCancel != nil {
		m.reconnectCancel()
	}
	if m.channelCancel != nil {
		m.channelCancel()
	}
	channelCtx, channelCancel := context.WithCancel(ctx)
	reconnectCtx, reconnectCancel := context.WithCancel(ctx)
	m.channelCtx = channelCtx
	m.channelCancel = channelCancel
	m.reconnectCtx = reconnectCtx
	m.reconnectCancel = reconnectCancel

	// Always start the outbound dispatcher — channels may be added later via Reload().
	dispatchCtx, cancel := context.WithCancel(ctx)
	drain := make(chan struct{})
	done := make(chan struct{})
	stats := &drainStats{}
	m.dispatchTask = &asyncTask{cancel: cancel, drain: drain, done: done, stats: stats}
	go func() {
		defer close(done)
		m.dispatchOutboundWithDrain(dispatchCtx, drain, stats)
	}()

	if len(m.channels) == 0 {
		m.mu.Unlock()
		slog.Warn("no channels enabled")
		return nil
	}

	entries := make([]namedChannel, 0, len(m.channels))
	for name, channel := range m.channels {
		m.starting[name]++
		if hc, ok := channel.(interface{ MarkStarting(string) }); ok {
			hc.MarkStarting("Starting")
		}
		m.syncChannelHealthLocked(name, channel)
		entries = append(entries, namedChannel{name: name, ch: channel})
	}
	m.mu.Unlock()

	slog.Info("starting all channels", "count", len(entries))

	var (
		startWg  sync.WaitGroup
		started  atomic.Int32
		failed   atomic.Int32
		retrying atomic.Int32
	)

	for _, entry := range entries {
		startWg.Add(1)
		go func(name string, channel Channel) {
			defer startWg.Done()
			slog.Info("starting channel", "channel", name)
			err := channel.Start(channelCtx)

			m.mu.Lock()
			if m.channels[name] != channel {
				m.endChannelStartLocked(name)
				m.mu.Unlock()
				return
			}
			if err != nil {
				m.recordChannelStartFailureLocked(name, channel, "", err)
				snap := m.health[name]
				scheduled := false
				if snap.Retryable {
					scheduled = m.scheduleReconnectLocked(name)
					if scheduled {
						retrying.Add(1)
					}
				}
				m.endChannelStartLocked(name)
				m.mu.Unlock()
				failed.Add(1)
				slog.Error("failed to start channel",
					"channel", name, "retryable", snap.Retryable, "retrying", scheduled, "error", err)
				return
			}
			m.syncChannelHealthLocked(name, channel)
			m.endChannelStartLocked(name)
			m.mu.Unlock()
			started.Add(1)
		}(entry.name, entry.ch)
	}

	startWg.Wait()

	startedCount := int(started.Load())
	failedCount := int(failed.Load())
	retryingCount := int(retrying.Load())
	if failedCount == 0 {
		slog.Info("all channels started", "count", startedCount)
	} else {
		slog.Warn("channels started with failures",
			"started", startedCount,
			"failed", failedCount,
			"total", len(entries),
			"retrying", retryingCount,
		)
	}
	return nil
}

// StopAll gracefully stops all channels and the outbound dispatch loop.
func (m *Manager) StopAll(ctx context.Context) error {
	m.mu.Lock()
	slog.Info("stopping all channels")
	task := m.dispatchTask
	m.dispatchTask = nil
	reconnectCancel := m.reconnectCancel
	m.reconnectCancel = nil
	m.reconnectCtx = nil
	for name := range m.reconnectors {
		m.cancelReconnectLocked(name)
	}
	m.mu.Unlock()

	// Cancel and wait for background reconnect loops before draining/stopping channels
	// so no retry attempt races with shutdown.
	if reconnectCancel != nil {
		reconnectCancel()
	}
	reconnectDone := make(chan struct{})
	go func() {
		m.reconnectWg.Wait()
		close(reconnectDone)
	}()
	reconnectTimer := time.NewTimer(reconnectShutdownWaitTimeout)
	select {
	case <-reconnectDone:
		reconnectTimer.Stop()
	case <-reconnectTimer.C:
		slog.Warn("timed out waiting for channel reconnect loops to stop",
			"timeout", reconnectShutdownWaitTimeout)
	case <-ctx.Done():
		reconnectTimer.Stop()
	}

	// Signal drain first WITHOUT cancelling dispatchCtx yet, so an in-flight
	// channel.Send keeps its live context while already-queued bus messages are
	// flushed to shards. Escalate to cancel only if drain exceeds its budget or
	// the caller cancels ctx. Mutex must not be held here because deliverOutbound
	// acquires m.mu.RLock().
	if task != nil {
		if task.drain != nil {
			close(task.drain)
		} else {
			task.cancel()
		}
		if task.done != nil {
			timer := time.NewTimer(outboundShutdownSendTimeout + 5*time.Second)
			defer timer.Stop()
			select {
			case <-task.done:
				if task.stats != nil {
					slog.Info("outbound dispatcher drain completed",
						"dropped", task.stats.dropped.Load())
				}
			case <-timer.C:
				var queuesRemaining, dropped int64
				if task.stats != nil {
					queuesRemaining = task.stats.activeSends.Load()
					dropped = task.stats.dropped.Load()
				}
				slog.Warn("outbound dispatcher drain timed out; cancelling in-flight sends",
					"queues_remaining", queuesRemaining, "dropped", dropped)
				task.cancel()
				<-task.done
			case <-ctx.Done():
				task.cancel()
			}
		}
		task.cancel()
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.channelCancel != nil {
		m.channelCancel()
		m.channelCancel = nil
		m.channelCtx = nil
	}

	for name, channel := range m.channels {
		slog.Info("stopping channel", "channel", name)
		if err := channel.Stop(ctx); err != nil {
			m.recordHealthLocked(name, NewFailedChannelHealth("Failed to stop channel", err))
			slog.Error("error stopping channel", "channel", name, "error", err)
			continue
		}
		if hc, ok := channel.(interface{ MarkStopped(string) }); ok {
			hc.MarkStopped("Stopped")
		}
		m.syncChannelHealthLocked(name, channel)
	}

	slog.Info("all channels stopped")
	return nil
}

// GetChannel returns a channel by name.
func (m *Manager) GetChannel(name string) (Channel, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	channel, ok := m.channels[name]
	return channel, ok
}

// ClearGroupApproval removes a chat from a channel's in-memory pairing
// approval cache (BaseChannel.approvedGroups). Used when a group pairing is
// revoked so the bot re-enters the pairing gate on the next message instead of
// continuing to reply as if it were still approved. Channels that don't embed
// BaseChannel are ignored.
func (m *Manager) ClearGroupApproval(channelName, chatID string) {
	m.mu.RLock()
	ch, ok := m.channels[channelName]
	m.mu.RUnlock()
	if !ok {
		return
	}
	if c, ok := ch.(interface{ ClearGroupApproval(string) }); ok {
		c.ClearGroupApproval(chatID)
	}
}

// GetStatus returns the running status of all channels.
func (m *Manager) GetStatus() map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()

	status := make(map[string]any, len(m.health)+len(m.channels))
	for name, snapshot := range m.health {
		status[name] = m.attachReconnectStatusLocked(name, snapshot)
	}
	for name, channel := range m.channels {
		live := snapshotChannelHealth(channel)
		prev, hasPrev := m.health[name]
		snap := mergeLiveWithStoredHealth(prev, hasPrev, live)
		status[name] = m.attachReconnectStatusLocked(name, snap)
	}
	return status
}

func mergeLiveWithStoredHealth(prev ChannelHealth, hasPrev bool, live ChannelHealth) ChannelHealth {
	if !hasPrev {
		return live
	}
	switch {
	case live.CheckedAt.After(prev.CheckedAt):
		return mergeChannelHealth(prev, live)
	case live.State != prev.State || live.Running != prev.Running:
		return mergeChannelHealth(prev, live)
	default:
		snap := prev
		if live.ChannelType != "" {
			snap.ChannelType = live.ChannelType
		}
		snap.Running = live.Running
		return snap
	}
}

// GetEnabledChannels returns the names of all enabled channels.
func (m *Manager) GetEnabledChannels() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	names := make([]string, 0, len(m.channels))
	for name := range m.channels {
		names = append(names, name)
	}
	return names
}

// RegisterChannel adds a channel to the manager.
func (m *Manager) RegisterChannel(name string, channel Channel) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancelReconnectLocked(name)
	m.wireChannelLocked(name, channel)
	m.channels[name] = channel
	m.channelGen[name]++
	if hc, ok := channel.(interface{ MarkRegistered(string) }); ok {
		hc.MarkRegistered("Configured")
	}
	m.syncChannelHealthLocked(name, channel)
}

// ReplaceChannel swaps the registered channel instance for name while preserving
// its accumulated failure history (used during background reconnect and manual restart).
func (m *Manager) ReplaceChannel(name string, channel Channel) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.wireChannelLocked(name, channel)
	if prev, ok := m.health[name]; ok {
		if rh, ok := channel.(interface{ RestoreHealthHistory(ChannelHealth) }); ok {
			rh.RestoreHealthHistory(prev)
		}
	}
	m.channels[name] = channel
	m.channelGen[name]++
	if hc, ok := channel.(interface{ MarkStarting(string) }); ok {
		hc.MarkStarting("Reconnecting")
	}
	m.syncChannelHealthLocked(name, channel)
}

func (m *Manager) wireChannelLocked(name string, channel Channel) {
	// Propagate contact collector to channels that embed BaseChannel.
	if m.contactCollector != nil {
		if bc, ok := channel.(interface{ SetContactCollector(*store.ContactCollector) }); ok {
			bc.SetContactCollector(m.contactCollector)
		}
	}
	if m.systemMessages != nil {
		if sm, ok := channel.(interface {
			SetSystemMessages(*systemmessages.Resolver)
		}); ok {
			sm.SetSystemMessages(m.systemMessages)
		}
	}
	if hc, ok := channel.(interface {
		SetHealthChangeCallback(func(ChannelHealth))
	}); ok {
		hc.SetHealthChangeCallback(func(snapshot ChannelHealth) {
			if snapshot.State == ChannelHealthStateFailed && snapshot.Retryable {
				go m.handleRuntimeHealthChange(name, channel, snapshot)
			}
		})
	}
}

// SetSystemMessages sets the resolver propagated to channels registered now and
// in the future.
func (m *Manager) SetSystemMessages(r *systemmessages.Resolver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.systemMessages = r
	for _, channel := range m.channels {
		if sm, ok := channel.(interface {
			SetSystemMessages(*systemmessages.Resolver)
		}); ok {
			sm.SetSystemMessages(r)
		}
	}
}

// RecordHealth stores runtime health for an instance, including failures before registration.
func (m *Manager) RecordHealth(name string, snapshot ChannelHealth) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordHealthLocked(name, snapshot)
}

// RecordFailure stores a classified failure snapshot for an instance.
func (m *Manager) RecordFailure(name, summary string, err error) {
	m.RecordHealth(name, NewFailedChannelHealth(summary, err))
}

// RecordFailureForType stores a classified failure snapshot for an instance before registration exists.
func (m *Manager) RecordFailureForType(name, channelType, summary string, err error) {
	m.RecordHealth(name, NewFailedChannelHealthForType(channelType, summary, err))
}

func (m *Manager) recordChannelStartFailure(name string, channel Channel, summary string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordChannelStartFailureLocked(name, channel, summary, err)
}

func (m *Manager) recordChannelStartFailureLocked(name string, channel Channel, summary string, err error) {
	info := ClassifyChannelError(err)
	if summary == "" {
		summary = info.Summary
	}

	prev := m.health[name]
	current := snapshotChannelHealth(channel)
	if isFailureState(current.State) {
		if current.ChannelType == "" {
			current.ChannelType = channel.Type()
		}
		if current.Summary == "" {
			current.Summary = summary
		}
		if current.Detail == "" {
			current.Detail = info.Detail
		}
		if current.FailureKind == "" {
			current.FailureKind = info.Kind
		}
		if prev.FailureCount > 0 && current.FailureCount <= prev.FailureCount {
			current.FailureCount = prev.FailureCount + 1
			current.ConsecutiveFailures = prev.ConsecutiveFailures + 1
		}
		m.recordHealthLocked(name, current)
		return
	}

	if hc, ok := channel.(interface {
		MarkFailed(string, string, ChannelFailureKind, bool)
	}); ok {
		hc.MarkFailed(summary, info.Detail, info.Kind, info.Retryable)
		snap := snapshotChannelHealth(channel)
		if prev.FailureCount > 0 && snap.FailureCount <= prev.FailureCount {
			snap.FailureCount = prev.FailureCount + 1
			snap.ConsecutiveFailures = prev.ConsecutiveFailures + 1
		}
		m.recordHealthLocked(name, snap)
		return
	}

	m.recordHealthLocked(name, NewChannelHealthForType(
		channel.Type(),
		ChannelHealthStateFailed,
		summary,
		info.Detail,
		info.Kind,
		info.Retryable,
	))
}

// SetContactCollector sets the contact collector for all current and future channels.
func (m *Manager) SetContactCollector(cc *store.ContactCollector) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.contactCollector = cc
	for _, ch := range m.channels {
		if bc, ok := ch.(interface{ SetContactCollector(*store.ContactCollector) }); ok {
			bc.SetContactCollector(cc)
		}
	}
}

// ChannelTypeForName returns the platform type for a channel instance name.
// Reads directly from the Channel.Type() method — no separate map needed.
func (m *Manager) ChannelTypeForName(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if ch, ok := m.channels[name]; ok {
		return ch.Type()
	}
	return ""
}

// ChannelTenantID returns the tenant UUID for a channel instance.
// Zero UUID means legacy/config-based channel (no tenant scope).
// Returns (tenantID, exists).
func (m *Manager) ChannelTenantID(channelName string) (uuid.UUID, bool) {
	m.mu.RLock()
	ch, ok := m.channels[channelName]
	m.mu.RUnlock()
	if !ok {
		return uuid.Nil, false
	}
	if tc, ok := ch.(interface{ TenantID() uuid.UUID }); ok {
		return tc.TenantID(), true
	}
	return uuid.Nil, true // legacy channel without tenant scope
}

// ListGroupMembers delegates to the channel's GroupMemberProvider if available.
func (m *Manager) ListGroupMembers(ctx context.Context, channelName, chatID string) ([]GroupMember, error) {
	m.mu.RLock()
	ch, ok := m.channels[channelName]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("channel %q not found", channelName)
	}
	gmp, ok := ch.(GroupMemberProvider)
	if !ok {
		return nil, fmt.Errorf("channel %q does not support listing group members", channelName)
	}
	return gmp.ListGroupMembers(ctx, chatID)
}

// ListGroups delegates to the channel's GroupListProvider if available.
func (m *Manager) ListGroups(ctx context.Context, channelName string) ([]GroupInfo, error) {
	m.mu.RLock()
	ch, ok := m.channels[channelName]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("channel %q not found", channelName)
	}
	glp, ok := ch.(GroupListProvider)
	if !ok {
		return nil, fmt.Errorf("channel %q does not support listing groups", channelName)
	}
	return glp.ListGroups(ctx)
}

// ResolveGroupTitle delegates to the channel's GroupTitleProvider if available.
func (m *Manager) ResolveGroupTitle(ctx context.Context, channelName, chatID string) (string, error) {
	m.mu.RLock()
	ch, ok := m.channels[channelName]
	m.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("channel %q not found", channelName)
	}
	gtp, ok := ch.(GroupTitleProvider)
	if !ok {
		return "", fmt.Errorf("channel %q does not support resolving group titles", channelName)
	}
	return gtp.ResolveGroupTitle(ctx, chatID)
}

// ResolveGroupTitles delegates to the channel's batch GroupTitlesProvider when available.
func (m *Manager) ResolveGroupTitles(ctx context.Context, channelName string, chatIDs []string) (map[string]string, error) {
	m.mu.RLock()
	ch, ok := m.channels[channelName]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("channel %q not found", channelName)
	}
	gtp, ok := ch.(GroupTitlesProvider)
	if !ok {
		return nil, fmt.Errorf("channel %q does not support resolving group titles", channelName)
	}
	return gtp.ResolveGroupTitles(ctx, chatIDs)
}

// ResolveGroupDisplayTitle resolves a presentation-only title for a group.
// It is deliberately separate from ResolveGroupTitle so callers that need a
// platform's raw title keep their existing contract.
func (m *Manager) ResolveGroupDisplayTitle(ctx context.Context, channelName, chatID string) (string, error) {
	m.mu.RLock()
	ch, ok := m.channels[channelName]
	m.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("channel %q not found", channelName)
	}
	provider, ok := ch.(GroupDisplayTitleProvider)
	if !ok {
		return "", fmt.Errorf("channel %q does not support resolving group display titles", channelName)
	}
	return provider.ResolveGroupDisplayTitle(ctx, chatID)
}

// ManageTelegram delegates a whitelisted Telegram management action to a
// Telegram-capable channel instance.
func (m *Manager) ManageTelegram(ctx context.Context, channelName string, req TelegramManagerRequest) (TelegramManagerResult, error) {
	m.mu.RLock()
	ch, ok := m.channels[channelName]
	m.mu.RUnlock()
	if !ok {
		return TelegramManagerResult{}, fmt.Errorf("channel %q not found", channelName)
	}
	mp, ok := ch.(TelegramManagerProvider)
	if !ok {
		return TelegramManagerResult{}, fmt.Errorf("channel %q does not support Telegram management", channelName)
	}
	return mp.ManageTelegram(ctx, req)
}

// UnregisterChannel removes a channel from the manager.
func (m *Manager) UnregisterChannel(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancelReconnectLocked(name)
	m.channelGen[name]++
	delete(m.channels, name)
	delete(m.health, name)
}

func (m *Manager) recordHealthLocked(name string, snapshot ChannelHealth) {
	prev := m.health[name]
	if snapshot.ChannelType == "" {
		switch {
		case prev.ChannelType != "":
			snapshot.ChannelType = prev.ChannelType
		case m.channels[name] != nil:
			snapshot.ChannelType = m.channels[name].Type()
		default:
			snapshot.ChannelType = name
		}
	}
	m.health[name] = mergeChannelHealth(prev, snapshot)
}

func (m *Manager) syncChannelHealthLocked(name string, channel Channel) {
	m.recordHealthLocked(name, snapshotChannelHealth(channel))
}

func snapshotChannelHealth(channel Channel) ChannelHealth {
	if reporter, ok := channel.(interface{ HealthSnapshot() ChannelHealth }); ok {
		snapshot := reporter.HealthSnapshot()
		snapshot.ChannelType = channel.Type()
		snapshot.Enabled = true
		snapshot.Running = channel.IsRunning()
		return snapshot
	}

	state := ChannelHealthStateStopped
	summary := "Stopped"
	if channel.IsRunning() {
		state = ChannelHealthStateHealthy
		summary = "Connected"
	}
	return ChannelHealth{
		ChannelType: channel.Type(),
		Enabled:     true,
		Running:     channel.IsRunning(),
		State:       state,
		Summary:     summary,
	}
}
