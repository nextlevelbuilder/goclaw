package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// ghAdapter implements the CredentialAdapter contract for the `gh` CLI binary.
//
// Legacy env-vars credentials (credential_type NULL/""/"env") pass through
// untouched so existing GH_TOKEN configurations keep working bit-for-bit.
// Typed credentials ("pat" or "github_app") enforce host_scope against the
// effective command target (explicit flags, URLs, repo specs, and local git
// remotes), then inject GH_TOKEN (for github.com / *.ghe.com / github.localhost)
// or GH_ENTERPRISE_TOKEN (for GHES) plus GH_HOST into the spawned `gh` process
// only and register the token with the per-request scrubber.
type ghAdapter struct{}

func (ghAdapter) Name() string { return "gh" }

// SupportsSandbox reports true because ghAdapter only injects environment
// variables (GH_TOKEN / GH_ENTERPRISE_TOKEN / GH_HOST) and never writes host
// ephemeral files, so both env-only and typed credentials work inside sandboxes.
func (ghAdapter) SupportsSandbox() bool { return true }

// ShouldInject returns true for subcommands that interact with GitHub.
// Purely local commands (`version`, `help`, `completion`) skip injection so
// they neither mint installation tokens nor emit unnecessary audit lines.
func (ghAdapter) ShouldInject(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch argv[0] {
	case "version", "--version", "help", "--help", "-h", "completion":
		return false
	}
	return true
}

func (ghAdapter) Prepare(ctx context.Context, bin *store.SecureCLIBinary, cred *store.SecureCLIUserCredential, argv []string) (*Injection, error) {
	if cred == nil {
		return &Injection{}, nil
	}
	typ := ""
	if cred.CredentialType != nil {
		typ = strings.TrimSpace(*cred.CredentialType)
	}
	// Legacy env-vars rows: passthrough so existing GH_TOKEN env setups stay intact.
	if typ == "" || typ == "env" {
		return &Injection{}, nil
	}

	credHostRaw := ""
	if cred.HostScope != nil {
		credHostRaw = *cred.HostScope
	}

	switch typ {
	case "pat":
		token, err := decodePATToken(cred.EncryptedEnv)
		if err != nil {
			return nil, err
		}
		if err := validateTokenShape(token); err != nil {
			return nil, err
		}
		host := "github.com"
		if strings.TrimSpace(credHostRaw) != "" {
			normalized, err := normalizeHost(credHostRaw)
			if err != nil {
				return nil, fmt.Errorf("gh adapter: normalize host_scope: %w", err)
			}
			host = normalized
		}
		if err := validateGHTargetHost(ctx, bin, argv, ExecCwdFromContext(ctx), host); err != nil {
			return nil, err
		}
		return buildGHAuthInjection(host, token), nil

	case "github_app":
		host, err := normalizeHost(credHostRaw)
		if err != nil {
			return nil, fmt.Errorf("gh adapter: host_scope required for github_app: %w", err)
		}
		// Enforce host_scope BEFORE minting a token so mismatched targets fail
		// closed without making an outbound GitHub API call.
		if err := validateGHTargetHost(ctx, bin, argv, ExecCwdFromContext(ctx), host); err != nil {
			return nil, err
		}
		token, err := mintGitHubAppToken(ctx, host, cred.EncryptedEnv)
		if err != nil {
			return nil, err
		}
		return buildGHAuthInjection(host, token), nil

	default:
		return nil, fmt.Errorf("gh adapter: unsupported credential_type %q", typ)
	}
}

// isGHCloudHost mirrors `gh` CLI's host classification (`gh help environment`):
// GH_TOKEN authenticates to github.com, *.ghe.com, and github.localhost;
// all other hosts are treated as GitHub Enterprise Server and use GH_ENTERPRISE_TOKEN.
func isGHCloudHost(host string) bool {
	h, _, _ := splitHostPortOptional(strings.ToLower(strings.TrimSpace(host)))
	return h == "github.com" || h == "github.localhost" || strings.HasSuffix(h, ".ghe.com")
}

func buildGHAuthInjection(host, token string) *Injection {
	if host != "" && !isGHCloudHost(host) {
		return &Injection{
			Env: map[string]string{
				"GH_ENTERPRISE_TOKEN": token,
				"GH_HOST":             host,
			},
			ScrubValues: []string{token},
		}
	}
	env := map[string]string{
		"GH_TOKEN": token,
	}
	if host != "" {
		env["GH_HOST"] = host
	}
	return &Injection{
		Env:         env,
		ScrubValues: []string{token},
	}
}

// ghTextValueFlags lists `gh` flags that always consume a single text/payload
// value argument (never a boolean flag), so unrelated URLs inside payload text
// (e.g. `--body "See https://example.com"` or `--homepage https://example.com`)
// are not misclassified as target GitHub hosts. Ambiguous short flags like `-w`
// (`--web` on `gh pr view`, `--workflow` on `gh run list`) or `-c` (`--comments`)
// are intentionally excluded so they cannot mask a following positional URL.
var ghTextValueFlags = map[string]bool{
	"-b": true, "--body": true,
	"--title": true,
	"--notes": true,
	"--description": true,
	"--homepage": true,
	"-q": true, "--jq": true, "--template": true,
	"-f": true, "--raw-field": true, "-F": true, "--field": true,
	"-H": true, "--header": true,
	"-S": true, "--search": true,
}

// validateGHTargetHost ensures every destination host implied or explicitly
// requested by a `gh` invocation matches credHost. Because `gh` sends
// GH_ENTERPRISE_TOKEN to any non-github.com host (and GH_TOKEN to any cloud
// host), injecting a host-scoped credential without validating destination
// overrides (`--hostname`, `-R`/`--repo`, full URLs, `GH_REPO`, or local git
// remotes) would leak the credential to arbitrary hosts.
func validateGHTargetHost(ctx context.Context, bin *store.SecureCLIBinary, argv []string, cwd, credHost string) error {
	hasExplicitTarget := false
	afterDoubleDash := false
	skipNextValue := false
	topCmd := ""

	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if skipNextValue {
			skipNextValue = false
			continue
		}

		if !afterDoubleDash {
			if arg == "--" {
				afterDoubleDash = true
				continue
			}

			// Explicit --hostname flag (overrides GH_HOST for `gh api`, etc.)
			if arg == "--hostname" {
				if i+1 >= len(argv) {
					return fmt.Errorf("gh adapter: --hostname requires a value")
				}
				i++
				if err := verifyGHTargetHostMatch(argv[i], credHost); err != nil {
					return err
				}
				hasExplicitTarget = true
				continue
			}
			if val, ok := strings.CutPrefix(arg, "--hostname="); ok {
				if err := verifyGHTargetHostMatch(val, credHost); err != nil {
					return err
				}
				hasExplicitTarget = true
				continue
			}

			// Explicit -R / --repo flag (`[HOST/]OWNER/REPO` or full URL)
			if arg == "-R" || arg == "--repo" {
				if i+1 >= len(argv) {
					return fmt.Errorf("gh adapter: %s requires a value", arg)
				}
				i++
				if err := verifyGHRepoSpecHostMatch(argv[i], credHost); err != nil {
					return err
				}
				hasExplicitTarget = true
				continue
			}
			if val, ok := strings.CutPrefix(arg, "--repo="); ok {
				if err := verifyGHRepoSpecHostMatch(val, credHost); err != nil {
					return err
				}
				hasExplicitTarget = true
				continue
			}
			if val, ok := strings.CutPrefix(arg, "-R="); ok {
				if err := verifyGHRepoSpecHostMatch(val, credHost); err != nil {
					return err
				}
				hasExplicitTarget = true
				continue
			}
			if strings.HasPrefix(arg, "-R") && len(arg) > 2 {
				if err := verifyGHRepoSpecHostMatch(arg[2:], credHost); err != nil {
					return err
				}
				hasExplicitTarget = true
				continue
			}

			if strings.HasPrefix(arg, "-") {
				if !strings.Contains(arg, "=") && ghTextValueFlags[arg] {
					skipNextValue = true
				}
				continue
			}
		}

		// Positional argument
		if topCmd == "" {
			topCmd = arg
			continue
		}
		if looksLikeNetworkURL(arg) {
			if err := verifyGHTargetHostMatch(arg, credHost); err != nil {
				return err
			}
			hasExplicitTarget = true
			continue
		}
		if topCmd == "repo" && looksLikeHostRepoSpec(arg) {
			if err := verifyGHRepoSpecHostMatch(arg, credHost); err != nil {
				return err
			}
			hasExplicitTarget = true
		}
	}

	// If binary/grant env sets GH_REPO with a host prefix and argv did not
	// explicitly override the target, validate GH_REPO's host too.
	if !hasExplicitTarget && bin != nil && len(bin.EncryptedEnv) > 0 {
		if envMap, err := store.FlattenSecureCLIEnv(bin.EncryptedEnv); err == nil {
			if ghRepo := strings.TrimSpace(envMap["GH_REPO"]); ghRepo != "" {
				if err := verifyGHRepoSpecHostMatch(ghRepo, credHost); err != nil {
					return err
				}
				hasExplicitTarget = true
			}
		}
	}

	// When no explicit host/repo target was provided and the subcommand infers
	// its target from local git remotes (e.g. `gh pr list`, `gh issue list`, or
	// `gh api repos/{owner}/{repo}`), reject if cwd is a git repo with any remote
	// pointing to a different host. Commands like `gh api user` target GH_HOST
	// directly and must not be blocked by an unrelated cwd git remote.
	if !hasExplicitTarget && ghCommandUsesCwdGitRemotes(topCmd, argv) {
		if err := validateCwdGitRemotesMatchHost(ctx, cwd, credHost); err != nil {
			return err
		}
	}
	return nil
}

func ghCommandUsesCwdGitRemotes(topCmd string, argv []string) bool {
	switch topCmd {
	case "api":
		for _, a := range argv {
			if strings.Contains(a, "{owner}") || strings.Contains(a, "{repo}") ||
				strings.Contains(a, ":owner") || strings.Contains(a, ":repo") {
				return true
			}
		}
		return false
	case "search", "gist", "org", "status", "project", "ssh-key", "gpg-key", "codespace":
		return false
	default:
		return true
	}
}

func looksLikeNetworkURL(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "ssh://") {
		return true
	}
	// scp-style git@host:owner/repo
	return !strings.Contains(s, "://") && strings.Contains(s, "@") && strings.Contains(s, ":")
}

func looksLikeHostRepoSpec(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "/") {
		return false
	}
	parts := strings.Split(s, "/")
	return len(parts) >= 3 && (strings.Contains(parts[0], ".") || strings.Contains(parts[0], ":"))
}

func verifyGHRepoSpecHostMatch(repoSpec, credHost string) error {
	spec := strings.TrimSpace(repoSpec)
	if spec == "" {
		return fmt.Errorf("gh adapter: empty repo specification")
	}
	if looksLikeNetworkURL(spec) {
		return verifyGHTargetHostMatch(spec, credHost)
	}
	parts := strings.Split(spec, "/")
	if len(parts) >= 3 {
		return verifyGHTargetHostMatch(parts[0], credHost)
	}
	// OWNER/REPO without host prefix uses GH_HOST (which we pin to credHost).
	return nil
}

func verifyGHTargetHostMatch(rawTarget, credHost string) error {
	raw := strings.TrimSpace(rawTarget)
	if raw == "" {
		return fmt.Errorf("gh adapter: empty target host")
	}
	hostStr := raw
	if looksLikeNetworkURL(raw) {
		lower := strings.ToLower(raw)
		if strings.HasPrefix(lower, "http://") {
			return fmt.Errorf("gh adapter: plaintext HTTP target URLs are not allowed")
		}
		if strings.Contains(lower, "://") && !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "ssh://") {
			return fmt.Errorf("gh adapter: unsupported target URL scheme")
		}
		parsed, err := parseHostFromGitURL(raw)
		if err != nil {
			return fmt.Errorf("gh adapter: invalid target URL: %w", err)
		}
		hostStr = parsed
	}
	targetHost, err := normalizeGHTargetHost(hostStr)
	if err != nil {
		return fmt.Errorf("gh adapter: invalid target host: %w", err)
	}
	if targetHost != credHost {
		return fmt.Errorf("gh adapter: credential host %q does not match target host %q", credHost, targetHost)
	}
	return nil
}

// normalizeGHTargetHost canonicalizes a GitHub hostname and maps well-known
// GitHub API/upload subdomains back to their base host so `gh api
// https://api.github.com/user` matches host_scope="github.com".
func normalizeGHTargetHost(rawHost string) (string, error) {
	normalized, err := normalizeHost(rawHost)
	if err != nil {
		return "", err
	}
	switch normalized {
	case "api.github.com", "uploads.github.com":
		return "github.com", nil
	}
	if strings.HasPrefix(normalized, "api.") && strings.HasSuffix(normalized, ".ghe.com") {
		return strings.TrimPrefix(normalized, "api."), nil
	}
	return normalized, nil
}

// validateCwdGitRemotesMatchHost inspects `.git/config` remote URLs in cwd
// using hardened `git config --get-regexp`. Non-git directories return nil.
func validateCwdGitRemotesMatchHost(ctx context.Context, cwd, credHost string) error {
	args := []string{"-C", cwd, "config", "--get-regexp", `^remote\..*\.url$`}
	if cwd == "" {
		args = []string{"config", "--get-regexp", `^remote\..*\.url$`}
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(),
		"GIT_ALLOW_PROTOCOL=https:http:ssh:git",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
	)
	out, err := cmd.Output()
	if err != nil {
		// Exit code 1 (no remotes) or 128 (not a git repo): no local remote host.
		return nil
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Format: `remote.<name>.url <url>`
		_, remoteURL, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		remoteURL = strings.TrimSpace(remoteURL)
		if !looksLikeNetworkURL(remoteURL) {
			continue
		}
		if err := verifyGHTargetHostMatch(remoteURL, credHost); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	RegisterAdapter(ghAdapter{})
}
