package providers

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseJSONResponse_IsErrorResult(t *testing.T) {
	const result = `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 529 overloaded"}`
	for name, out := range map[string]string{"object": result, "array": "[" + result + "]"} {
		t.Run(name, func(t *testing.T) {
			resp, err := parseJSONResponse([]byte(out))
			if err != nil {
				t.Fatalf("parseJSONResponse: %v", err)
			}
			if resp.FinishReason != "error" {
				t.Errorf("FinishReason = %q, want error", resp.FinishReason)
			}
		})
	}
}

func TestClaudeCLIChat_ExitErrorKeepsAPIMessage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the fake CLI")
	}
	for name, out := range map[string]string{
		"result field": `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 529 overloaded"}`,
		"error field":  `[{"type":"result","subtype":"error","is_error":true,"error":"API Error: 529 overloaded"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cli := filepath.Join(dir, "claude")
			script := "#!/bin/sh\necho '" + out + "'\nexit 1\n"
			if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			p := NewClaudeCLIProvider(cli, WithClaudeCLIWorkDir(dir))
			_, err := p.Chat(context.Background(), ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
			})
			if err == nil || !strings.Contains(err.Error(), "API Error: 529 overloaded") {
				t.Fatalf("err = %v, want it to carry the API error", err)
			}
		})
	}
}
