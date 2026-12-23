package agent

import (
	"context"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

func TestSanitizeHistory_MergeKeepsCurrentTurnMark(t *testing.T) {
	got, _ := sanitizeHistory([]providers.Message{
		{Role: "user", Content: "earlier"},
		{Role: "user", Content: "now", CurrentTurn: true},
	})
	if len(got) != 1 || !got[0].CurrentTurn {
		t.Errorf("got %+v, want one merged message marked as the current turn", got)
	}
}

func TestCompactMessagesInPlace_SummaryInheritsCurrentTurnMark(t *testing.T) {
	loop := newPressureLoop(&nopSessionStore{}, &capturingProvider{response: "summary"})
	for _, tt := range []struct {
		name   string
		marked int
		want   bool
	}{
		{"current message summarized", 2, true},
		{"current message kept", 9, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			history := buildTokenHistory(10, 1000)
			history[tt.marked].CurrentTurn = true
			got := loop.compactMessagesInPlace(context.Background(), history)
			if len(got) == 0 {
				t.Fatal("history was not compacted")
			}
			if got[0].CurrentTurn != tt.want {
				t.Errorf("summary CurrentTurn = %v, want %v", got[0].CurrentTurn, tt.want)
			}
		})
	}
}

func TestRequestBudgetExceededError_ExcessTokens(t *testing.T) {
	err := &RequestBudgetExceededError{InputTokens: 950, OutputReserve: 100, ContextWindow: 1000}
	if got := err.ExcessTokens(); got != 50 {
		t.Errorf("ExcessTokens() = %d, want 50", got)
	}
}
