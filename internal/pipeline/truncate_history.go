package pipeline

import (
	"log/slog"
	"sort"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

// TruncateOldestMessages returns how many of the oldest messages to drop so that
// fits accepts the remaining suffix. It needs no LLM, so it still works when
// summarization fails.
//
// The kept suffix always starts at a user message, never separates a tool call
// from its results, and always contains the whole current turn (the current user
// message and everything after it). Returns 0 when nothing has to be dropped or
// when even the current turn alone does not fit.
//
// fits must be monotonic: if it accepts a suffix, it accepts every shorter one.
func TruncateOldestMessages(msgs []providers.Message, fits func(kept []providers.Message) (bool, error)) (int, error) {
	turn := CurrentTurnStart(msgs)
	if turn <= 0 {
		return 0, nil
	}
	cuts := []int{0}
	for i := 1; i < turn; i++ {
		if msgs[i].Role == "user" && !toolResultAhead(msgs, i) {
			cuts = append(cuts, i)
		}
	}
	cuts = append(cuts, turn)

	var fitErr error
	n := sort.Search(len(cuts), func(i int) bool {
		if fitErr != nil {
			return true
		}
		ok, err := fits(msgs[cuts[i]:])
		if err != nil {
			fitErr = err
		}
		return ok
	})
	if fitErr != nil {
		return 0, fitErr
	}
	if n == len(cuts) {
		return 0, nil
	}
	return cuts[n], nil
}

// CurrentTurnStart returns the index of the message that opened the current turn,
// falling back to the last user message. Returns -1 when there is no user message.
func CurrentTurnStart(msgs []providers.Message) int {
	lastUser := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].CurrentTurn {
			return i
		}
		if lastUser < 0 && msgs[i].Role == "user" {
			lastUser = i
		}
	}
	return lastUser
}

// toolResultAhead reports whether a tool result follows msgs[i] before the next
// assistant message, meaning msgs[i] sits between a tool call and its results.
func toolResultAhead(msgs []providers.Message, i int) bool {
	for _, msg := range msgs[i+1:] {
		switch msg.Role {
		case "tool":
			return true
		case "assistant":
			return false
		}
	}
	return false
}

// truncateForFinalRequestBudget drops the oldest history until the request's
// messages fit the budget. Pending messages are not persisted yet, so they are
// counted but never dropped.
func (s *ThinkStage) truncateForFinalRequestBudget(state *RunState, estimate FinalRequestEstimate) (bool, error) {
	history := state.Messages.History()
	pending := state.Messages.Pending()
	budget := estimate.CompactTargetTokens - estimate.ToolTokens

	dropped, err := TruncateOldestMessages(history, func(kept []providers.Message) (bool, error) {
		msgs := make([]providers.Message, 0, 1+len(kept)+len(pending))
		msgs = append(msgs, state.Messages.System())
		msgs = append(msgs, kept...)
		msgs = append(msgs, pending...)
		tokens, _, err := countBudgetInput(s.deps, state.Model, providers.ChatRequest{Messages: msgs})
		return tokens <= budget, err
	})
	if err != nil || dropped == 0 {
		return false, err
	}
	state.Messages.SetHistory(history[dropped:])
	state.Prune.HistoryTruncated = true
	slog.Warn("final_context.history_truncated",
		"session_key", state.Input.SessionKey,
		"run_id", state.RunID,
		"dropped_msgs", dropped,
		"kept_msgs", len(history)-dropped,
	)
	return true, nil
}
