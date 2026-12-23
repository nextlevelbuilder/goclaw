package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/i18n"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

// truncationDeps has a 75-token input budget (len(content) counts as tokens) and a
// summarizer that always fails.
func truncationDeps(callLLM func(providers.ChatRequest) (*providers.ChatResponse, error)) PipelineDeps {
	return PipelineDeps{
		TokenCounter: finalRequestBudgetCounter{},
		Config: PipelineConfig{
			ContextWindow: 100, MaxTokens: 10, MaxIterations: 10,
			Compaction: &config.CompactionConfig{MaxRequestShare: 0.85},
		},
		CompactMessages: func(context.Context, []providers.Message, string) ([]providers.Message, error) {
			return nil, ErrNotCompacted
		},
		CallLLM: func(_ context.Context, _ *RunState, req providers.ChatRequest) (*providers.ChatResponse, error) {
			return callLLM(req)
		},
	}
}

func thinkOnly(d *PipelineDeps) []Stage {
	return []Stage{NewThinkStage(d), NewObserveStage(d)}
}

func messageContents(msgs []providers.Message) string {
	parts := make([]string, len(msgs))
	for i, msg := range msgs {
		parts[i] = strings.TrimRight(msg.Content, ".")
	}
	return strings.Join(parts, ",")
}

func pad(name string, tokens int) string {
	return name + strings.Repeat(".", tokens-len(name))
}

// Text-only history gives the tool-result pruner nothing to trim, so without the
// summarizer truncation is the only step left.
func TestPipeline_TextOnlyHistory_SummarizerDown_TruncatesAndAnswers(t *testing.T) {
	t.Parallel()
	var sent []providers.Message
	deps := truncationDeps(func(req providers.ChatRequest) (*providers.ChatResponse, error) {
		sent = req.Messages
		return &providers.ChatResponse{Content: "answer", FinishReason: "stop"}, nil
	})
	var pressure bool
	deps.MaybeSummarize = func(_ context.Context, _ string, p bool) { pressure = p }

	state := defaultState()
	state.Messages.SetSystem(providers.Message{Role: "system", Content: "sys"})
	state.Messages.SetHistory([]providers.Message{
		{Role: "user", Content: pad("q1", 20)}, {Role: "assistant", Content: pad("a1", 20)},
		{Role: "user", Content: pad("q2", 20)}, {Role: "assistant", Content: pad("a2", 20)},
		{Role: "user", Content: pad("q3", 20)},
	})

	result := runBudgetPipeline(t, deps, state, thinkOnly)

	if result.Content != "answer" {
		t.Fatalf("Content = %q, want the model's answer", result.Content)
	}
	if got, want := messageContents(sent), "sys,q2,a2,q3"; got != want {
		t.Errorf("sent messages = %q, want %q", got, want)
	}
	if !pressure {
		t.Error("MaybeSummarize pressure = false, want true after truncation")
	}
}

func TestPipeline_TruncationWithoutCompactor_ReportsPressure(t *testing.T) {
	t.Parallel()
	deps := truncationDeps(func(providers.ChatRequest) (*providers.ChatResponse, error) {
		return &providers.ChatResponse{Content: "answer", FinishReason: "stop"}, nil
	})
	deps.CompactMessages = nil
	var pressure bool
	deps.MaybeSummarize = func(_ context.Context, _ string, p bool) { pressure = p }
	state := defaultState()
	state.Messages.SetHistory([]providers.Message{
		{Role: "user", Content: pad("q1", 60)}, {Role: "assistant", Content: pad("a1", 10)},
		{Role: "user", Content: pad("q2", 10)},
	})

	if result := runBudgetPipeline(t, deps, state, thinkOnly); result.Content != "answer" {
		t.Fatalf("Content = %q, want the model's answer", result.Content)
	}
	if !pressure {
		t.Error("MaybeSummarize pressure = false, want true after truncation")
	}
}

func TestThinkStage_Truncation_KeepsToolPairsTogetherAndPending(t *testing.T) {
	t.Parallel()
	var sent []providers.Message
	deps := truncationDeps(func(req providers.ChatRequest) (*providers.ChatResponse, error) {
		sent = req.Messages
		return &providers.ChatResponse{Content: "ok", FinishReason: "stop"}, nil
	})
	state := defaultState()
	state.Messages.SetHistory([]providers.Message{
		{Role: "user", Content: pad("q1", 30)},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "old", Name: "exec"}}},
		{Role: "tool", ToolCallID: "old", Content: pad("r1", 20)}, // the first 30 tokens alone would be enough
		{Role: "assistant", Content: pad("a1", 10)},
		{Role: "user", Content: pad("q2", 10)},
	})
	state.Messages.AppendPending(providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "new", Name: "exec"}}})
	state.Messages.AppendPending(providers.Message{Role: "tool", ToolCallID: "new", Content: pad("r2", 20)})

	if err := NewThinkStage(&deps).Execute(context.Background(), state); err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	if got, want := messageContents(sent), ",q2,,r2"; got != want {
		t.Errorf("sent messages = %q, want %q", got, want)
	}
	if got := len(state.Messages.Pending()); got != 2 {
		t.Errorf("pending len = %d, want 2 (still to be persisted)", got)
	}
}

func TestPipeline_OversizeCurrentTurn_StopsWithNoticeAndKeepsHistory(t *testing.T) {
	t.Parallel()
	deps := truncationDeps(func(providers.ChatRequest) (*providers.ChatResponse, error) {
		t.Error("CallLLM must not run while the request exceeds the context budget")
		return &providers.ChatResponse{Content: "unexpected", FinishReason: "stop"}, nil
	})
	state := defaultState()
	state.Messages.SetHistory([]providers.Message{
		{Role: "user", Content: "q1"}, {Role: "assistant", Content: "a1"},
		{Role: "user", Content: pad("q2", 90)},
	})

	result := runBudgetPipeline(t, deps, state, thinkOnly)

	if want := i18n.T("en", i18n.MsgContextBudgetExceeded); result.Content != want {
		t.Errorf("Content = %q, want the context budget notice", result.Content)
	}
	if got := messageContents(state.Messages.History()[:3]); got != "q1,a1,q2" {
		t.Errorf("history = %q, want it unchanged", got)
	}
}

type sizedBudgetErr struct {
	fakeBudgetErr
	excess int
}

func (e sizedBudgetErr) ExcessTokens() int { return e.excess }

// CallLLM can add content after prepareFinalRequest accepted the request, so the
// pre-transport guard may reject a request the stage's own estimate allows.
func TestPipeline_CallGuardRejects_TruncatesByMeasuredExcess(t *testing.T) {
	t.Parallel()
	calls := 0
	var sent []providers.Message
	deps := truncationDeps(func(req providers.ChatRequest) (*providers.ChatResponse, error) {
		calls++
		if calls == 1 {
			return nil, sizedBudgetErr{excess: 25}
		}
		sent = req.Messages
		return &providers.ChatResponse{Content: "answer", FinishReason: "stop"}, nil
	})
	state := defaultState()
	state.Messages.SetHistory([]providers.Message{
		{Role: "user", Content: pad("q1", 10)}, {Role: "assistant", Content: pad("a1", 10)},
		{Role: "user", Content: pad("q2", 10)}, {Role: "assistant", Content: pad("a2", 10)},
		{Role: "user", Content: pad("q3", 10)}, {Role: "assistant", Content: pad("a3", 10)},
		{Role: "user", Content: pad("q4", 10)},
	})

	result := runBudgetPipeline(t, deps, state, thinkOnly)

	if result.Content != "answer" || calls != 2 {
		t.Fatalf("Content = %q after %d calls, want the answer on the second call", result.Content, calls)
	}
	if got, want := messageContents(sent), ",q3,a3,q4"; got != want {
		t.Errorf("sent messages = %q, want %q", got, want)
	}
}

// A guard that rejects everything must end the run, and a pruner that always
// reports a change must not use up every attempt before truncation runs.
func TestPipeline_CallGuardAlwaysRejects_Stops(t *testing.T) {
	t.Parallel()
	calls := 0
	deps := truncationDeps(func(providers.ChatRequest) (*providers.ChatResponse, error) {
		calls++
		return nil, fakeBudgetErr{}
	})
	deps.Config.MaxIterations = 50
	deps.PruneMessages = func(msgs []providers.Message, _ int) ([]providers.Message, PruneStats) {
		return msgs, PruneStats{ResultsTrimmed: 1}
	}
	state := defaultState()
	state.Messages.SetHistory([]providers.Message{
		{Role: "user", Content: "q1"}, {Role: "assistant", Content: "a1"},
		{Role: "user", Content: "q2"},
	})

	result := runBudgetPipeline(t, deps, state, thinkOnly)

	if want := i18n.T("en", i18n.MsgContextBudgetExceeded); result.Content != want {
		t.Errorf("Content = %q, want the context budget notice", result.Content)
	}
	if want := maxBudgetReductionRetries + 1; calls != want {
		t.Errorf("CallLLM calls = %d, want %d", calls, want)
	}
	if got := state.Messages.History()[0].Content; got != "q2" {
		t.Errorf("oldest message = %q, want q2 (truncation got its turn)", got)
	}
}
