package tools

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDelegateOmittedModeReturnsSynchronously(t *testing.T) {
	tool := newDelegateTestTool(t, noopAgentLink{}, func(_ context.Context, _ DelegateRequest) (DelegateResult, error) {
		return DelegateResult{Content: "child answer"}, nil
	})

	result := tool.Execute(makeDelegateCtx(t), map[string]any{
		"agent_key": "child-agent",
		"task":      "answer the question",
	})
	if result == nil || result.IsError {
		t.Fatalf("omitted mode result = %#v", result)
	}
	if strings.Contains(result.ForLLM, "You will be notified") {
		t.Fatalf("omitted mode returned an async acknowledgement: %s", result.ForLLM)
	}
	var payload struct {
		Status  string `json:"status"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(result.ForLLM), &payload); err != nil {
		t.Fatalf("decode omitted-mode result: %v\n%s", err, result.ForLLM)
	}
	if payload.Status != "completed" || payload.Content != "child answer" {
		t.Fatalf("omitted mode payload = %+v, want completed child answer", payload)
	}

	props, ok := tool.Parameters()["properties"].(map[string]any)
	if !ok {
		t.Fatal("delegate schema has no properties")
	}
	modeSchema, ok := props["mode"].(map[string]any)
	if !ok {
		t.Fatal("delegate schema has no mode")
	}
	enum, ok := modeSchema["enum"].([]string)
	if !ok || len(enum) == 0 || enum[0] != "sync" {
		t.Fatalf("mode enum = %#v, want sync listed first", modeSchema["enum"])
	}
	desc, _ := modeSchema["description"].(string)
	if !strings.Contains(desc, "sync") || !strings.Contains(strings.ToLower(desc), "default") || strings.Contains(desc, "async: fire-and-forget (default)") {
		t.Fatalf("mode description = %q, want sync documented as the default", desc)
	}
}

func TestDelegateExplicitAsyncStillReturnsBeforeCompletion(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)

	tool := newDelegateTestTool(t, noopAgentLink{}, func(_ context.Context, _ DelegateRequest) (DelegateResult, error) {
		close(started)
		<-release
		return DelegateResult{Content: "later"}, nil
	})

	done := make(chan *Result, 1)
	go func() {
		done <- tool.Execute(makeDelegateCtx(t), map[string]any{
			"agent_key": "child-agent",
			"task":      "work in the background",
			"mode":      "async",
		})
	}()

	var result *Result
	select {
	case result = <-done:
	case <-time.After(2 * time.Second):
		unblock()
		t.Fatal("mode=async blocked the caller until the child finished")
	}
	if result == nil || result.IsError {
		t.Fatalf("async result = %#v", result)
	}
	if strings.Contains(result.ForLLM, "later") {
		t.Fatalf("mode=async included the child result: %s", result.ForLLM)
	}
	var payload struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(result.ForLLM), &payload); err != nil {
		t.Fatalf("decode async result: %v\n%s", err, result.ForLLM)
	}
	if payload.Status != "delegated" || !strings.Contains(payload.Message, "You will be notified") {
		t.Fatalf("async payload = %+v, want delegated acknowledgement", payload)
	}

	unblock()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("mode=async did not start the child")
	}
}
