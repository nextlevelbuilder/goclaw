package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type failingSummaryProvider struct {
	capturingProvider
	waitForTimeout bool
}

func (p *failingSummaryProvider) Chat(ctx context.Context, _ providers.ChatRequest) (*providers.ChatResponse, error) {
	if p.waitForTimeout {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, errors.New("summarizer down")
}

// ctxCheckingSessionStore records whether Save got a usable context.
type ctxCheckingSessionStore struct {
	*nopSessionStore
	saved chan error
}

func (s *ctxCheckingSessionStore) Save(ctx context.Context, _ string) error {
	s.saved <- ctx.Err()
	return nil
}

var _ store.SessionStore = (*ctxCheckingSessionStore)(nil)

func runFailedSummarize(t *testing.T, history []providers.Message, provider providers.Provider, cfg *config.CompactionConfig, pressure bool, setup ...func(*nopSessionStore)) *ctxCheckingSessionStore {
	t.Helper()
	sessions := &ctxCheckingSessionStore{
		nopSessionStore: &nopSessionStore{history: history},
		saved:           make(chan error, 1),
	}
	for _, fn := range setup {
		fn(sessions.nopSessionStore)
	}
	loop := newPressureLoop(sessions.nopSessionStore, provider)
	loop.sessions = sessions
	loop.compactionCfg = cfg
	loop.maybeSummarize(context.Background(), "sess-1", pressure)

	// The background goroutine holds the per-session lock until it is done.
	if mu, ok := loop.summarizeMu.Load("sess-1"); ok {
		lock := mu.(interface {
			Lock()
			Unlock()
		})
		lock.Lock()
		defer lock.Unlock()
	} else {
		t.Fatal("summarization was not triggered")
	}
	return sessions
}

func TestMaybeSummarize_SummarizerFailsUnderPressure_TruncatesToThreshold(t *testing.T) {
	history := buildTokenHistory(20, 150000) // 7500 tokens each; pressure threshold is 121808
	history[0].MediaRefs = []providers.MediaRef{{ID: "img-1", Kind: "image"}}
	sessions := runFailedSummarize(t, history, &failingSummaryProvider{}, nil, true)

	if got := len(sessions.history); got != 16 {
		t.Errorf("history len = %d, want 16 (only the oldest messages over the threshold dropped)", got)
	}
	if sessions.setSummaryCalls != 0 {
		t.Errorf("SetSummary calls = %d, want 0 (keep the existing summary)", sessions.setSummaryCalls)
	}
	if sessions.incrementCalls != 1 {
		t.Errorf("IncrementCompaction calls = %d, want 1", sessions.incrementCalls)
	}
	if refs := sessions.history[0].MediaRefs; len(refs) != 1 || refs[0].ID != "img-1" {
		t.Errorf("first kept message MediaRefs = %+v, want img-1 carried over", refs)
	}
}

func TestMaybeSummarize_SummarizerTimesOut_SavesWithFreshContext(t *testing.T) {
	sessions := runFailedSummarize(t, buildTokenHistory(20, 150000),
		&failingSummaryProvider{waitForTimeout: true}, &config.CompactionConfig{TimeoutSeconds: 1}, true)

	select {
	case err := <-sessions.saved:
		if err != nil {
			t.Errorf("Save context error = %v, want a live context after the summarizer timeout", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Save was not called after the summarizer timeout")
	}
}

func TestMaybeSummarize_SummarizerFailsWithoutPressure_KeepsHistory(t *testing.T) {
	sessions := runFailedSummarize(t, buildTokenHistory(20, 190000), &failingSummaryProvider{}, nil, false)

	if got := len(sessions.history); got != 20 {
		t.Errorf("history len = %d, want 20 (unchanged)", got)
	}
	if sessions.truncateCalls != 0 || sessions.incrementCalls != 0 {
		t.Errorf("truncate calls = %d, increment calls = %d; want 0", sessions.truncateCalls, sessions.incrementCalls)
	}
}

func TestMaybeSummarize_FailedSummary_KeepsToolPairsTogether(t *testing.T) {
	big := makeLongString(20000 * 3)
	history := []providers.Message{
		{Role: "user", Content: big},
		{Role: "assistant", Content: big, ToolCalls: []providers.ToolCall{{ID: "c1", Name: "exec"}}},
		{Role: "tool", ToolCallID: "c1", Content: big}, // dropping only up to here would orphan this result
		{Role: "assistant", Content: big},
		{Role: "user", Content: big},
		{Role: "assistant", Content: big},
		{Role: "user", Content: big},
		{Role: "assistant", Content: big},
	}
	sessions := runFailedSummarize(t, history, &failingSummaryProvider{}, nil, true)

	if got := len(sessions.history); got != 4 {
		t.Fatalf("history len = %d, want 4", got)
	}
	if sessions.history[0].Role != "user" {
		t.Errorf("first kept role = %q, want user", sessions.history[0].Role)
	}
}

func TestMaybeSummarize_FailedSummary_OversizeLastTurnKeepsHistory(t *testing.T) {
	history := buildTokenHistory(6, 6000)
	history[4].Content = makeLongString(200000 * 3)
	sessions := runFailedSummarize(t, history, &failingSummaryProvider{}, nil, true)

	if got := len(sessions.history); got != 6 {
		t.Errorf("history len = %d, want 6 (dropping older messages cannot help)", got)
	}
}

// A run that truncated its request stores calibration measured on what was left,
// which hides a large old message still in the stored session.
func TestMaybeSummarize_CalibrationFromTruncatedRun_StillTruncatesSession(t *testing.T) {
	history := append([]providers.Message{
		{Role: "user", Content: makeLongString(100000 * 3)},
		{Role: "assistant", Content: "ok"},
	}, buildTokenHistory(40, 80000)...)
	sessions := runFailedSummarize(t, history, &failingSummaryProvider{}, nil, true, func(s *nopSessionStore) {
		s.lastPromptTokens = 90000
		s.lastMsgCount = 40
	})

	if got := len(sessions.history); got != 40 {
		t.Errorf("history len = %d, want 40 (the large oldest turn dropped)", got)
	}
}
