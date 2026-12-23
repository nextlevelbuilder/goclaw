package pipeline

import (
	"context"
	"errors"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

func TestTruncateOldestMessages(t *testing.T) {
	t.Parallel()
	user := providers.Message{Role: "user", Content: "u"}
	current := providers.Message{Role: "user", Content: "now", CurrentTurn: true}
	assistant := providers.Message{Role: "assistant", Content: "a"}
	call := providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "c1", Name: "exec"}, {ID: "c2", Name: "exec"}}}
	result1 := providers.Message{Role: "tool", ToolCallID: "c1", Content: "r1"}
	result2 := providers.Message{Role: "tool", ToolCallID: "c2", Content: "r2"}

	tests := []struct {
		name     string
		msgs     []providers.Message
		maxMsgs  int
		wantDrop int
	}{
		{"empty history", nil, 0, 0},
		{"single message over budget", []providers.Message{current}, 0, 0},
		{"no user message", []providers.Message{assistant, assistant}, 1, 0},
		{"already fits", []providers.Message{user, assistant, current}, 3, 0},
		{"drops only what is needed", []providers.Message{user, assistant, user, assistant, current}, 3, 2},
		{"drops down to the current turn", []providers.Message{user, assistant, user, assistant, current}, 1, 4},
		{"limit inside a tool pair drops the pair", []providers.Message{user, call, result1, result2, assistant, user, assistant, current}, 6, 5},
		{"limit on a tool result drops the pair", []providers.Message{user, call, result1, result2, current}, 2, 4},
		{"user message between tool results is not a boundary", []providers.Message{user, call, result1, user, result2, assistant, user, assistant, current}, 6, 6},
		{"current turn keeps its own tool loop", []providers.Message{user, assistant, current, call, result1, result2}, 4, 2},
		{"in-run hint does not replace the current message", []providers.Message{user, assistant, current, call, result1, result2, user}, 1, 0},
		{"unmarked history protects the last user message", []providers.Message{user, assistant, user, assistant}, 2, 2},
		{"oversize current turn drops nothing", []providers.Message{user, assistant, current}, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := TruncateOldestMessages(tt.msgs, func(kept []providers.Message) (bool, error) {
				return len(kept) <= tt.maxMsgs, nil
			})
			if err != nil {
				t.Fatalf("TruncateOldestMessages() error: %v", err)
			}
			if got != tt.wantDrop {
				t.Errorf("dropped = %d, want %d", got, tt.wantDrop)
			}
		})
	}
}

func TestTruncateOldestMessages_CountErrorDropsNothing(t *testing.T) {
	t.Parallel()
	countErr := errors.New("count failed")
	got, err := TruncateOldestMessages(
		[]providers.Message{{Role: "user"}, {Role: "assistant"}, {Role: "user"}},
		func([]providers.Message) (bool, error) { return false, countErr },
	)
	if got != 0 || !errors.Is(err, countErr) {
		t.Errorf("got (%d, %v), want (0, %v)", got, err, countErr)
	}
}

func TestContextStage_MarksCurrentUserMessage(t *testing.T) {
	t.Parallel()
	deps := &PipelineDeps{
		BuildMessages: func(_ context.Context, _ *RunInput, _ []providers.Message, _ string) ([]providers.Message, error) {
			return []providers.Message{
				{Role: "system", Content: "sys"},
				{Role: "user", Content: "old"},
				{Role: "assistant", Content: "answer"},
				{Role: "user", Content: "now"},
			}, nil
		},
	}
	state := defaultState()
	if err := NewContextStage(deps).Execute(context.Background(), state); err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	for _, msg := range state.Messages.History() {
		if want := msg.Content == "now"; msg.CurrentTurn != want {
			t.Errorf("message %q: CurrentTurn = %v, want %v", msg.Content, msg.CurrentTurn, want)
		}
	}
}
