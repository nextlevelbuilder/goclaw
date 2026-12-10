package mcp

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/tools"
)

func TestManager_MaybeEnterSearchMode_DeterministicOrder(t *testing.T) {
	servers := []string{"srv_e", "srv_b", "srv_d", "srv_a", "srv_c"}
	const toolsPerServer = 10 // 50 total > mcpToolInlineMaxCount (40)

	var expectedAll []string
	for _, srv := range servers {
		for i := range toolsPerServer {
			bt := makeBridgeTool(srv, fmt.Sprintf("tool_%02d", i))
			expectedAll = append(expectedAll, bt.Name())
		}
	}
	slices.Sort(expectedAll)
	expectedInline := expectedAll[:mcpToolInlineMaxCount]
	expectedDeferred := expectedAll[mcpToolInlineMaxCount:]

	for iter := range 20 {
		reg := tools.NewRegistry()
		m := NewManager(reg)

		for _, srv := range servers {
			var names []string
			for i := range toolsPerServer {
				bt := makeBridgeTool(srv, fmt.Sprintf("tool_%02d", i))
				reg.Register(bt)
				names = append(names, bt.Name())
			}
			m.servers[srv] = &serverState{toolNames: names}
		}

		m.maybeEnterSearchMode()

		gotInline := m.ToolNames()
		if !slices.Equal(gotInline, expectedInline) {
			t.Fatalf("iter %d: inline tools mismatch:\ngot:  %v\nwant: %v", iter, gotInline, expectedInline)
		}

		m.mu.RLock()
		gotDeferred := make([]string, 0, len(m.deferredTools))
		for name := range m.deferredTools {
			gotDeferred = append(gotDeferred, name)
		}
		m.mu.RUnlock()
		slices.Sort(gotDeferred)

		if !slices.Equal(gotDeferred, expectedDeferred) {
			t.Fatalf("iter %d: deferred tools mismatch:\ngot:  %v\nwant: %v", iter, gotDeferred, expectedDeferred)
		}
	}
}
