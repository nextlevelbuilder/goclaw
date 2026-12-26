package channels

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/config"
)

const (
	defaultReconnectInitialDelay  = 5 * time.Second
	defaultReconnectMaxDelay      = 5 * time.Minute
	defaultReconnectBackoffFactor = 2.0
	reconnectShutdownWaitTimeout  = 10 * time.Second
)

// Sentinel errors returned by channel reconnect operations.
var (
	ErrChannelNotManaged        = errors.New("channel is not managed by instance loader")
	ErrChannelDisabled          = errors.New("channel instance is disabled")
	ErrChannelDeleted           = errors.New("channel instance no longer exists")
	ErrChannelRestartInProgress = errors.New("channel restart is still in progress")
)

// ReconnectConfig controls automatic background retry/reconnect behavior
// when a channel fails to start or disconnects due to a retryable error.
type ReconnectConfig struct {
	Enabled       bool
	InitialDelay  time.Duration
	MaxDelay      time.Duration
	BackoffFactor float64
	MaxAttempts   int // 0 = unlimited (capped at MaxDelay)
}

// DefaultReconnectConfig returns sensible production defaults for channel reconnect.
func DefaultReconnectConfig() ReconnectConfig {
	return ReconnectConfig{
		Enabled:       true,
		InitialDelay:  defaultReconnectInitialDelay,
		MaxDelay:      defaultReconnectMaxDelay,
		BackoffFactor: defaultReconnectBackoffFactor,
		MaxAttempts:   0,
	}
}

// ReconnectConfigFromConfig converts config.ChannelReconnectConfig into a normalized ReconnectConfig.
func ReconnectConfigFromConfig(cfg *config.ChannelReconnectConfig) ReconnectConfig {
	out := DefaultReconnectConfig()
	if cfg == nil {
		return out
	}
	if cfg.Enabled != nil {
		out.Enabled = *cfg.Enabled
	}
	if cfg.InitialDelaySec > 0 {
		out.InitialDelay = time.Duration(cfg.InitialDelaySec) * time.Second
	}
	if cfg.MaxDelaySec > 0 {
		out.MaxDelay = time.Duration(cfg.MaxDelaySec) * time.Second
	}
	if cfg.BackoffFactor >= 1.0 {
		out.BackoffFactor = cfg.BackoffFactor
	}
	if cfg.MaxAttempts >= 0 {
		out.MaxAttempts = cfg.MaxAttempts
	}
	return normalizeReconnectConfig(out)
}

func normalizeReconnectConfig(cfg ReconnectConfig) ReconnectConfig {
	if cfg.InitialDelay <= 0 {
		cfg.InitialDelay = defaultReconnectInitialDelay
	}
	if cfg.MaxDelay <= 0 {
		cfg.MaxDelay = defaultReconnectMaxDelay
	}
	if cfg.MaxDelay < cfg.InitialDelay {
		cfg.MaxDelay = cfg.InitialDelay
	}
	if cfg.BackoffFactor < 1.0 || math.IsNaN(cfg.BackoffFactor) || math.IsInf(cfg.BackoffFactor, 0) {
		cfg.BackoffFactor = defaultReconnectBackoffFactor
	}
	if cfg.MaxAttempts < 0 {
		cfg.MaxAttempts = 0
	}
	return cfg
}

// ChannelRestarter rebuilds and starts a managed channel by name (for example via InstanceLoader).
// Returning ErrChannelNotManaged tells Manager to fall back to restarting the currently
// registered Channel instance directly. Returning ErrChannelDisabled or ErrChannelDeleted
// terminates the reconnect loop immediately.
type ChannelRestarter func(ctx context.Context, name string) error

type channelReconnectState struct {
	cancel      context.CancelFunc
	gen         uint64
	attempt     int
	nextRetryAt time.Time
}

// computeReconnectBackoff computes min(base * factor^attempt, maxDelay) with ±20% jitter.
// Uses step-by-step multiplication with early capping so large attempt counts can never overflow.
func computeReconnectBackoff(base, maxDelay time.Duration, factor float64, attempt int) time.Duration {
	if base <= 0 {
		base = defaultReconnectInitialDelay
	}
	if maxDelay < base {
		maxDelay = base
	}
	if factor < 1.0 || math.IsNaN(factor) || math.IsInf(factor, 0) {
		factor = 1.0
	}

	delay := float64(base)
	capF := float64(maxDelay)
	for i := 0; i < attempt && delay < capF; i++ {
		delay *= factor
		if delay >= capF || math.IsInf(delay, 0) || math.IsNaN(delay) {
			delay = capF
			break
		}
	}

	d := time.Duration(delay)
	if d > maxDelay || d <= 0 {
		d = maxDelay
	}

	// Apply ±20% jitter so multiple failed channels behind a recovering proxy
	// do not reconnect in lockstep.
	if jitterRange := d / 5; jitterRange > 0 {
		jitter := time.Duration(rand.Int64N(int64(jitterRange)*2+1)) - jitterRange
		d += jitter
	}
	if d <= 0 {
		d = time.Millisecond
	}
	return d
}

// SetReconnectConfig updates the automatic background reconnect policy.
// Disabling reconnect cancels any currently waiting reconnect loops.
func (m *Manager) SetReconnectConfig(cfg ReconnectConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.reconnectCfg = normalizeReconnectConfig(cfg)
	if !m.reconnectCfg.Enabled {
		for name := range m.reconnectors {
			m.cancelReconnectLocked(name)
		}
	}
}

// SetChannelRestarter wires an optional callback used to rebuild and start a
// channel by name during background reconnect.
func (m *Manager) SetChannelRestarter(fn ChannelRestarter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.restarter = fn
}

// ChannelContextOr returns the manager's long-lived lifecycle context when StartAll
// has been called, or fallback otherwise.
func (m *Manager) ChannelContextOr(fallback context.Context) context.Context {
	m.mu.RLock()
	ctx := m.channelCtx
	m.mu.RUnlock()
	if ctx != nil {
		return ctx
	}
	return fallback
}

// GetChannelHealth returns the latest merged health snapshot for one channel.
func (m *Manager) GetChannelHealth(name string) (ChannelHealth, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	ch, hasCh := m.channels[name]
	prev, hasPrev := m.health[name]
	if !hasCh && !hasPrev {
		return ChannelHealth{}, false
	}
	if !hasCh {
		return m.attachReconnectStatusLocked(name, prev), true
	}

	live := snapshotChannelHealth(ch)
	snap := mergeLiveWithStoredHealth(prev, hasPrev, live)
	return m.attachReconnectStatusLocked(name, snap), true
}

// ScheduleReconnect schedules a background reconnect loop for name if reconnect
// is enabled and the manager has been started via StartAll. Safe to call repeatedly.
func (m *Manager) ScheduleReconnect(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.scheduleReconnectLocked(name)
}

func (m *Manager) beginChannelStart(name string) {
	m.mu.Lock()
	m.starting[name]++
	m.mu.Unlock()
}

func (m *Manager) endChannelStart(name string) {
	m.mu.Lock()
	m.endChannelStartLocked(name)
	m.mu.Unlock()
}

func (m *Manager) endChannelStartLocked(name string) {
	if m.starting[name] <= 1 {
		delete(m.starting, name)
	} else {
		m.starting[name]--
	}
}

func (m *Manager) scheduleReconnectLocked(name string) bool {
	if !m.reconnectCfg.Enabled {
		return false
	}
	if m.reconnectCtx == nil || m.reconnectCtx.Err() != nil {
		return false
	}
	if _, exists := m.reconnectors[name]; exists {
		return true
	}

	loopCtx, cancel := context.WithCancel(m.reconnectCtx)
	state := &channelReconnectState{
		cancel: cancel,
		gen:    m.channelGen[name],
	}
	m.reconnectors[name] = state
	m.reconnectWg.Add(1)
	go m.runReconnectLoop(loopCtx, name, state)
	return true
}

func (m *Manager) cancelReconnectLocked(name string) {
	if state, ok := m.reconnectors[name]; ok {
		delete(m.reconnectors, name)
		state.cancel()
	}
}

func (m *Manager) clearReconnectorIfCurrent(name string, state *channelReconnectState) {
	m.mu.Lock()
	m.clearReconnectorIfCurrentLocked(name, state)
	m.mu.Unlock()
}

func (m *Manager) clearReconnectorIfCurrentLocked(name string, state *channelReconnectState) {
	if cur, ok := m.reconnectors[name]; ok && cur == state {
		delete(m.reconnectors, name)
		state.cancel()
	}
}

func (m *Manager) attachReconnectStatusLocked(name string, snap ChannelHealth) ChannelHealth {
	state, ok := m.reconnectors[name]
	if !ok {
		return snap
	}
	if isFailureState(snap.State) || snap.State == ChannelHealthStateStarting {
		if state.attempt > 0 {
			snap.ReconnectAttempt = state.attempt
		}
		if isFailureState(snap.State) && !state.nextRetryAt.IsZero() {
			t := state.nextRetryAt
			snap.NextRetryAt = &t
		}
	}
	return snap
}

func (m *Manager) handleRuntimeHealthChange(name string, ch Channel, snapshot ChannelHealth) {
	if snapshot.State != ChannelHealthStateFailed || !snapshot.Retryable {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.reconnectCtx == nil || m.reconnectCtx.Err() != nil {
		return
	}
	if m.channels[name] != ch {
		return
	}
	if m.starting[name] > 0 {
		// An active Start/Reload/Reconnect call is already handling this failure.
		return
	}
	// Only treat this as an unsolicited runtime disconnect when the channel was
	// previously Healthy or Degraded. Startup/reconnect failures transition from
	// Starting/Failed and are managed directly by StartAll/runReconnectLoop.
	prev, hasPrev := m.health[name]
	if !hasPrev || (prev.State != ChannelHealthStateHealthy && prev.State != ChannelHealthStateDegraded) {
		return
	}
	m.syncChannelHealthLocked(name, ch)
	cur := m.health[name]
	if cur.State != ChannelHealthStateFailed || !cur.Retryable {
		return
	}
	if m.scheduleReconnectLocked(name) {
		slog.Warn("channel entered retryable failure state; scheduling reconnect",
			"channel", name, "summary", cur.Summary)
	}
}

func (m *Manager) runReconnectLoop(loopCtx context.Context, name string, state *channelReconnectState) {
	defer m.reconnectWg.Done()

	for {
		m.mu.Lock()
		if m.reconnectors[name] != state {
			m.mu.Unlock()
			return
		}
		cfg := m.reconnectCfg
		if !cfg.Enabled {
			m.clearReconnectorIfCurrentLocked(name, state)
			m.mu.Unlock()
			return
		}
		if cfg.MaxAttempts > 0 && state.attempt >= cfg.MaxAttempts {
			attempts := state.attempt
			m.clearReconnectorIfCurrentLocked(name, state)
			m.mu.Unlock()
			slog.Error("channel reconnect exhausted max attempts",
				"channel", name, "attempts", attempts, "max_attempts", cfg.MaxAttempts)
			return
		}
		delay := computeReconnectBackoff(cfg.InitialDelay, cfg.MaxDelay, cfg.BackoffFactor, state.attempt)
		nextAttempt := state.attempt + 1
		state.nextRetryAt = time.Now().UTC().Add(delay)
		m.mu.Unlock()

		slog.Info("scheduling channel reconnect",
			"channel", name, "attempt", nextAttempt, "delay", delay.Round(time.Millisecond))

		timer := time.NewTimer(delay)
		select {
		case <-loopCtx.Done():
			timer.Stop()
			m.clearReconnectorIfCurrent(name, state)
			return
		case <-timer.C:
		}

		m.mu.Lock()
		if m.reconnectors[name] != state {
			m.mu.Unlock()
			return
		}
		state.attempt = nextAttempt
		state.nextRetryAt = time.Time{}
		channelCtx := m.channelCtx
		if channelCtx == nil {
			channelCtx = context.Background()
		}
		restarter := m.restarter
		m.mu.Unlock()

		done, retryable := m.runSingleReconnectAttempt(loopCtx, channelCtx, name, restarter, state, nextAttempt)
		if done {
			m.clearReconnectorIfCurrent(name, state)
			return
		}
		if !retryable {
			m.clearReconnectorIfCurrent(name, state)
			return
		}
	}
}

// runSingleReconnectAttempt executes one reconnect attempt and reports:
//   - done=true when the loop should terminate (recovered, removed, disabled, cancelled)
//   - retryable=false when the failure is non-retryable and the loop should stop
func (m *Manager) runSingleReconnectAttempt(
	loopCtx context.Context,
	channelCtx context.Context,
	name string,
	restarter ChannelRestarter,
	state *channelReconnectState,
	attempt int,
) (done bool, retryable bool) {
	if loopCtx.Err() != nil {
		return true, false
	}

	if restarter != nil {
		err := restarter(channelCtx, name)
		if !errors.Is(err, ErrChannelNotManaged) {
			if err == nil {
				slog.Info("channel reconnected", "channel", name, "attempt", attempt)
				return true, false
			}
			if errors.Is(err, ErrChannelDeleted) || errors.Is(err, ErrChannelDisabled) {
				slog.Info("stopping channel reconnect: channel no longer active",
					"channel", name, "reason", err)
				return true, false
			}
			if errors.Is(err, ErrChannelRestartInProgress) {
				// Another restart (for example manual) is already running; yield and let it finish.
				return true, false
			}

			m.mu.RLock()
			snap, hasSnap := m.health[name]
			m.mu.RUnlock()
			if hasSnap && !snap.Retryable {
				slog.Warn("stopping channel reconnect: non-retryable failure",
					"channel", name, "attempt", attempt, "failure_kind", snap.FailureKind, "error", err)
				return false, false
			}
			slog.Warn("channel reconnect attempt failed",
				"channel", name, "attempt", attempt, "error", err)
			return false, true
		}
	}

	// Fallback: direct channel registered without InstanceLoader (config-based or test channel).
	m.mu.Lock()
	if state != nil && m.reconnectors[name] != state {
		m.mu.Unlock()
		return true, false
	}
	ch, ok := m.channels[name]
	if !ok {
		m.mu.Unlock()
		return true, false
	}
	m.starting[name]++
	if hc, ok := ch.(interface{ MarkStarting(string) }); ok {
		hc.MarkStarting("Reconnecting")
	}
	m.syncChannelHealthLocked(name, ch)
	m.mu.Unlock()

	err := startChannelWithBound(channelCtx, ch)

	m.mu.Lock()
	if m.channels[name] != ch {
		m.endChannelStartLocked(name)
		m.mu.Unlock()
		return true, false
	}
	if err == nil {
		m.syncChannelHealthLocked(name, ch)
		m.endChannelStartLocked(name)
		m.mu.Unlock()
		slog.Info("channel reconnected", "channel", name, "attempt", attempt)
		return true, false
	}
	m.recordChannelStartFailureLocked(name, ch, "", err)
	snap := m.health[name]
	m.endChannelStartLocked(name)
	m.mu.Unlock()

	if !snap.Retryable {
		slog.Warn("stopping channel reconnect: non-retryable failure",
			"channel", name, "attempt", attempt, "failure_kind", snap.FailureKind, "error", err)
		return false, false
	}
	slog.Warn("channel reconnect attempt failed",
		"channel", name, "attempt", attempt, "error", err)
	return false, true
}

// startChannelWithBound invokes ch.Start(ctx) while bounding how long the caller waits
// by reloadStartTimeout, matching InstanceLoader.startChannelWithTimeout semantics.
// ctx is passed unchanged so long-lived channel goroutines are not cancelled when the wait ends.
func startChannelWithBound(ctx context.Context, ch Channel) error {
	startErr := make(chan error, 1)
	go func() { startErr <- ch.Start(ctx) }()

	timer := time.NewTimer(reloadStartTimeout)
	defer timer.Stop()

	select {
	case err := <-startErr:
		return err
	case <-timer.C:
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		if stopErr := ch.Stop(stopCtx); stopErr != nil {
			slog.Warn("failed to stop timed-out channel", "channel", ch.Name(), "type", ch.Type(), "error", stopErr)
		}
		stopCancel()

		go func() {
			err := <-startErr
			if err != nil {
				slog.Warn("channel start returned after timeout",
					"channel", ch.Name(), "type", ch.Type(), "error", err)
				return
			}
			slog.Warn("channel start succeeded after timeout; already stopped",
				"channel", ch.Name(), "type", ch.Type())
		}()

		return fmt.Errorf("start timed out after %s (type=%s)", reloadStartTimeout, ch.Type())
	}
}
