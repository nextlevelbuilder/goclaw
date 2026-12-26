package tools

import (
	"testing"
	"time"
)

func TestExtractBin(t *testing.T) {
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{
			name:    "simple command",
			command: "git status",
			want:    "git",
		},
		{
			name:    "absolute path",
			command: "/usr/bin/git status",
			want:    "git",
		},
		{
			name:    "unquoted env assignment",
			command: "FOO=bar git status",
			want:    "git",
		},
		{
			name:    "quoted operator in env value",
			command: `X="a;b" git status`,
			want:    "git",
		},
		{
			name:    "append env assignment",
			command: "X+=1 ls",
			want:    "ls",
		},
		{
			name:    "double-quoted env value with spaces",
			command: `GIT_AUTHOR_NAME="Jane Doe" git commit -m "init"`,
			want:    "git",
		},
		{
			name:    "multiple quoted env values with spaces",
			command: `FOO='a b' BAR="c d" /usr/local/bin/python3 app.py`,
			want:    "python3",
		},
		{
			name:    "quoted binary path with spaces",
			command: `"/opt/my tools/mybin" --flag`,
			want:    "mybin",
		},
		{
			name:    "quoted binary name with spaces",
			command: `"/opt/my tools/my bin" --flag`,
			want:    "my bin",
		},
		{
			name:    "only quoted env assignment",
			command: `GIT_AUTHOR_NAME="Jane Doe"`,
			want:    "",
		},
		{
			name:    "empty command",
			command: "   ",
			want:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := extractBin(tt.command); got != tt.want {
				t.Errorf("extractBin(%q) = %q, want %q", tt.command, got, tt.want)
			}
		})
	}
}

func TestExecApprovalQuotedCommands(t *testing.T) {
	t.Run("safe bin with quoted env var containing spaces", func(t *testing.T) {
		mgr := NewExecApprovalManager(ExecApprovalConfig{
			Security: ExecSecurityFull,
			Ask:      ExecAskOnMiss,
		})
		got := mgr.CheckCommand(`GIT_AUTHOR_NAME="Jane Doe" git commit -m "init"`)
		if got != "allow" {
			t.Errorf("CheckCommand() = %q, want %q", got, "allow")
		}
	})

	t.Run("allowlist matches quoted binary path with spaces", func(t *testing.T) {
		mgr := NewExecApprovalManager(ExecApprovalConfig{
			Security:  ExecSecurityAllowlist,
			Ask:       ExecAskOff,
			Allowlist: []string{"mybin"},
		})
		got := mgr.CheckCommand(`"/opt/my tools/mybin" --flag`)
		if got != "allow" {
			t.Errorf("CheckCommand() = %q, want %q", got, "allow")
		}
	})

	t.Run("allow-always records real binary instead of quoted env fragment", func(t *testing.T) {
		mgr := NewExecApprovalManager(ExecApprovalConfig{
			Security: ExecSecurityAllowlist,
			Ask:      ExecAskOnMiss,
		})

		done := make(chan error, 1)
		go func() {
			_, err := mgr.RequestApproval(`GIT_AUTHOR_NAME="Jane Doe" custom-tool run`, "agent-1", 2*time.Second)
			done <- err
		}()

		var pendingID string
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if pending := mgr.ListPending(); len(pending) > 0 {
				pendingID = pending[0].ID
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if pendingID == "" {
			t.Fatal("expected a pending approval")
		}
		if err := mgr.Resolve(pendingID, ApprovalAllowAlways); err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("RequestApproval() error = %v", err)
		}

		if got := mgr.CheckCommand("custom-tool status"); got != "allow" {
			t.Errorf("CheckCommand(custom-tool status) = %q, want %q", got, "allow")
		}
		if got := mgr.CheckCommand(`Doe"`); got != "ask" {
			t.Errorf("CheckCommand(Doe\") = %q, want %q", got, "ask")
		}
	})
}

func TestExecApprovalSubstitutionAndOperatorsAsk(t *testing.T) {
	mgr := NewExecApprovalManager(ExecApprovalConfig{
		Security: ExecSecurityFull,
		Ask:      ExecAskOnMiss,
	})
	for _, command := range []string{
		`X="$(touch /tmp/pwn)" ls`,
		"X=\"`touch /tmp/pwn`\" ls",
		`<cat python9 x.py`,
		`"$(touch /tmp/pwn)/ls"`,
		`ls; python9 x.py`,
		`X="unterminated ls`,
		`X="a b";curl ls`,
		`X="a b"&&curl ls`,
		`X="a b"|curl ls`,
		`X="a b">/tmp/f ls`,
		`X=a;curl ls`,
		`curl&&Y=/bin/ls`,
		`"/tmp/my tool";/bin/ls`,
		"X=\"$\\\n(curl a)\" ls",
		"X=a\rls curl a",
		`X=$'\'' curl ' ls`,
		`X=${Y:-"a b" ls } curl a`,
		`X="a b" Y=$[1+ ls ] curl a`,
		`A[0]=/ls curl a`,
		`A[0]+=/ls curl a`,
		`A[1/1]=/ls curl a`,
		`A[4/2]+=x/git curl a`,
		`X=1 A[0]=x/git curl a`,
		`1X=/ls curl a`,
	} {
		if got := mgr.CheckCommand(command); got != "ask" {
			t.Errorf("CheckCommand(%q) = %q, want %q", command, got, "ask")
		}
	}
}
