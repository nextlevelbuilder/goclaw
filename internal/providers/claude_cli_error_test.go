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

func TestClaudeCLIChat_EmptyFailedResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the fake CLI")
	}
	const result = `{"type":"result","subtype":"success","is_error":true,"result":"","error":""}`
	const assistant = `{"type":"assistant","message":{"content":[{"type":"text","text":"partial answer"}]}}`
	for name, out := range map[string]string{
		"object":               result,
		"array":                "[" + result + "]",
		"array with assistant": "[" + assistant + "," + result + "]",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cli := filepath.Join(dir, "claude")
			script := "#!/bin/sh\necho '" + out + "'\nexit 0\n"
			if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			p := NewClaudeCLIProvider(cli, WithClaudeCLIWorkDir(dir))
			resp, err := p.Chat(context.Background(), ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
			})
			if resp != nil || err == nil || err.Error() != "claude-cli: result error (no message)" {
				t.Fatalf("Chat = (%+v, %v), want nil response and an explicit result error", resp, err)
			}
		})
	}
}

func TestClaudeCLIChatStream_ExitErrorKeepsAPIMessage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the fake CLI")
	}
	const assistant = `{"type":"assistant","message":{"content":[{"type":"text","text":"partial answer"}]}}`
	for name, out := range map[string]string{
		"result field":         `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 529 overloaded"}`,
		"error field":          `{"type":"result","subtype":"error","is_error":true,"error":"API Error: 529 overloaded"}`,
		"assistant then error": assistant + "\n" + `{"type":"result","subtype":"error","is_error":true,"error":"API Error: 529 overloaded"}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cli := filepath.Join(dir, "claude")
			script := "#!/bin/sh\nprintf '%s\\n' '" + out + "'\nexit 1\n"
			if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			p := NewClaudeCLIProvider(cli, WithClaudeCLIWorkDir(dir))
			resp, err := p.ChatStream(context.Background(), ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
			}, func(StreamChunk) {})
			if resp != nil || err == nil || !strings.Contains(err.Error(), "API Error: 529 overloaded") {
				t.Fatalf("ChatStream = (%+v, %v), want nil response and error carrying API error", resp, err)
			}
		})
	}
}

func TestClaudeCLIChatStream_ErrorResultOnZeroExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the fake CLI")
	}
	const assistant = `{"type":"assistant","message":{"content":[{"type":"text","text":"partial answer"}]}}`
	const emptyErr = `{"type":"result","subtype":"success","is_error":true,"result":"","error":""}`
	cases := []struct {
		name    string
		out     string
		wantErr string
	}{
		{
			name:    "result field",
			out:     `{"type":"result","subtype":"success","is_error":true,"result":"API Error: 529 overloaded"}`,
			wantErr: "claude-cli: result error: API Error: 529 overloaded",
		},
		{
			name:    "error field",
			out:     `{"type":"result","subtype":"error","is_error":true,"error":"API Error: 529 overloaded"}`,
			wantErr: "claude-cli: result error: API Error: 529 overloaded",
		},
		{
			name:    "empty error",
			out:     emptyErr,
			wantErr: "claude-cli: result error (no message)",
		},
		{
			name:    "assistant then empty error",
			out:     assistant + "\n" + emptyErr,
			wantErr: "claude-cli: result error (no message)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cli := filepath.Join(dir, "claude")
			script := "#!/bin/sh\nprintf '%s\\n' '" + tc.out + "'\nexit 0\n"
			if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			p := NewClaudeCLIProvider(cli, WithClaudeCLIWorkDir(dir))
			resp, err := p.ChatStream(context.Background(), ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
			}, func(StreamChunk) {})
			if resp != nil || err == nil || err.Error() != tc.wantErr {
				t.Fatalf("ChatStream = (%+v, %v), want nil response and %q", resp, err, tc.wantErr)
			}
		})
	}
}
