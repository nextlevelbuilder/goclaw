package tools

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func generateTestRSAKeyPEM(t *testing.T, pkcs8 bool) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	if pkcs8 {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
		}
		return key, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	}
	der := x509.MarshalPKCS1PrivateKey(key)
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}))
}

func TestValidateGitHubAppConfig(t *testing.T) {
	_, pkcs1PEM := generateTestRSAKeyPEM(t, false)
	_, pkcs8PEM := generateTestRSAKeyPEM(t, true)

	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey: %v", err)
	}
	edDER, err := x509.MarshalPKCS8PrivateKey(edPriv)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey(ed25519): %v", err)
	}
	edPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: edDER}))

	encryptedPEM := "-----BEGIN ENCRYPTED PRIVATE KEY-----\nMIIB\n-----END ENCRYPTED PRIVATE KEY-----\n"

	tests := []struct {
		name           string
		appID          string
		installationID string
		pem            string
		wantErr        error
	}{
		{
			name:           "valid PKCS#1 with numeric app ID",
			appID:          "123456",
			installationID: "78901234",
			pem:            pkcs1PEM,
		},
		{
			name:           "valid PKCS#8 with client ID and CRLF",
			appID:          "Iv23liAbCdEf123456",
			installationID: "987654321",
			pem:            strings.ReplaceAll(pkcs8PEM, "\n", "\r\n"),
		},
		{
			name:           "empty app_id",
			appID:          "   ",
			installationID: "12345",
			pem:            pkcs1PEM,
			wantErr:        ErrGitHubAppInvalid,
		},
		{
			name:           "app_id with whitespace",
			appID:          "123 456",
			installationID: "12345",
			pem:            pkcs1PEM,
			wantErr:        ErrGitHubAppInvalid,
		},
		{
			name:           "non-numeric installation_id",
			appID:          "123456",
			installationID: "../other",
			pem:            pkcs1PEM,
			wantErr:        ErrGitHubAppInvalid,
		},
		{
			name:           "non-RSA private key rejected",
			appID:          "123456",
			installationID: "12345",
			pem:            edPEM,
			wantErr:        ErrGitHubAppKeyInvalid,
		},
		{
			name:           "encrypted private key rejected",
			appID:          "123456",
			installationID: "12345",
			pem:            encryptedPEM,
			wantErr:        ErrGitHubAppKeyInvalid,
		},
		{
			name:           "garbage PEM rejected",
			appID:          "123456",
			installationID: "12345",
			pem:            "not-a-pem",
			wantErr:        ErrGitHubAppKeyInvalid,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateGitHubAppConfig(tc.appID, tc.installationID, tc.pem)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestSignGitHubAppJWT_VerifiesRS256(t *testing.T) {
	key, _ := generateTestRSAKeyPEM(t, false)
	now := time.Unix(1_700_000_000, 0)

	tok, err := signGitHubAppJWT("424242", key, now)
	if err != nil {
		t.Fatalf("signGitHubAppJWT: %v", err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT segments, got %d", len(parts))
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	var hdr map[string]string
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		t.Fatalf("unmarshal header: %v", err)
	}
	if hdr["alg"] != "RS256" || hdr["typ"] != "JWT" {
		t.Fatalf("unexpected header: %#v", hdr)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var claims struct {
		IAT int64  `json:"iat"`
		EXP int64  `json:"exp"`
		ISS string `json:"iss"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		t.Fatalf("unmarshal claims: %v", err)
	}
	if claims.ISS != "424242" {
		t.Fatalf("iss = %q, want 424242", claims.ISS)
	}
	if claims.IAT != now.Add(-60*time.Second).Unix() || claims.EXP != now.Add(9*time.Minute).Unix() {
		t.Fatalf("unexpected timestamps: iat=%d exp=%d", claims.IAT, claims.EXP)
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode sig: %v", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sigBytes); err != nil {
		t.Fatalf("RS256 signature verification failed: %v", err)
	}
}

func TestGitHubAppMinter_EndpointDerivation(t *testing.T) {
	m := newGitHubAppTokenMinter()
	if got := m.endpointFor("github.com", "999"); got != "https://api.github.com/app/installations/999/access_tokens" {
		t.Fatalf("github.com endpoint = %q", got)
	}
	if got := m.endpointFor("github.corp.example:8443", "999"); got != "https://github.corp.example:8443/api/v3/app/installations/999/access_tokens" {
		t.Fatalf("GHES endpoint = %q", got)
	}
}

func TestGitHubAppMinter_CachesAndRefreshesNearExpiry(t *testing.T) {
	key, keyPEM := generateTestRSAKeyPEM(t, false)
	var calls atomic.Int32
	currentTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.URL.Path != "/app/installations/555/access_tokens" {
			t.Errorf("path = %s", r.URL.Path)
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			t.Errorf("missing Bearer auth header")
		}
		jwtTok := strings.TrimPrefix(auth, "Bearer ")
		parts := strings.Split(jwtTok, ".")
		if len(parts) != 3 {
			t.Errorf("malformed JWT")
		} else {
			sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
			sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
				t.Errorf("server could not verify JWT: %v", err)
			}
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token":      "ghs_test_token_" + string(rune('0'+n)),
			"expires_at": currentTime.Add(1 * time.Hour).Format(time.RFC3339),
		})
	}))
	defer srv.Close()

	minter := newGitHubAppTokenMinter()
	minter.baseURLOverride = srv.URL
	minter.nowFn = func() time.Time { return currentTime }

	blob, _ := json.Marshal(map[string]string{
		"app_id":          "1001",
		"installation_id": "555",
		"private_key":     keyPEM,
	})

	tok1, err := minter.mint(context.Background(), "github.com", blob)
	if err != nil {
		t.Fatalf("first mint failed: %v", err)
	}
	if tok1 != "ghs_test_token_1" {
		t.Fatalf("tok1 = %q", tok1)
	}

	// Still well before expiry → cache hit, zero extra HTTP calls.
	currentTime = currentTime.Add(30 * time.Minute)
	tok2, err := minter.mint(context.Background(), "github.com", blob)
	if err != nil {
		t.Fatalf("cached mint failed: %v", err)
	}
	if tok2 != tok1 || calls.Load() != 1 {
		t.Fatalf("expected cache hit: tok2=%q calls=%d", tok2, calls.Load())
	}

	// Within 5-minute refresh margin → re-mints.
	currentTime = currentTime.Add(26 * time.Minute) // T+56m (4m left)
	tok3, err := minter.mint(context.Background(), "github.com", blob)
	if err != nil {
		t.Fatalf("refresh mint failed: %v", err)
	}
	if tok3 != "ghs_test_token_2" || calls.Load() != 2 {
		t.Fatalf("expected refresh: tok3=%q calls=%d", tok3, calls.Load())
	}

	// Reset cache forces immediate re-mint.
	minter.reset()
	tok4, err := minter.mint(context.Background(), "github.com", blob)
	if err != nil {
		t.Fatalf("post-reset mint failed: %v", err)
	}
	if tok4 != "ghs_test_token_3" || calls.Load() != 3 {
		t.Fatalf("expected post-reset mint: tok4=%q calls=%d", tok4, calls.Load())
	}
}

func TestGitHubAppMinter_RefusesRedirectsAndSanitizesErrors(t *testing.T) {
	_, keyPEM := generateTestRSAKeyPEM(t, false)
	blob, _ := json.Marshal(map[string]string{
		"app_id":          "1001",
		"installation_id": "555",
		"private_key":     keyPEM,
	})

	t.Run("redirect refused", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
		}))
		defer srv.Close()

		m := newGitHubAppTokenMinter()
		m.baseURLOverride = srv.URL
		_, err := m.mint(context.Background(), "github.com", blob)
		if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
			t.Fatalf("expected HTTP 302 error on redirect, got: %v", err)
		}
	})

	t.Run("non-2xx sanitized", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
		}))
		defer srv.Close()

		m := newGitHubAppTokenMinter()
		m.baseURLOverride = srv.URL
		_, err := m.mint(context.Background(), "github.com", blob)
		if err == nil || !strings.Contains(err.Error(), "HTTP 401: Bad credentials") {
			t.Fatalf("expected sanitized 401 error, got: %v", err)
		}
		if strings.Contains(err.Error(), "BEGIN RSA PRIVATE KEY") {
			t.Fatalf("private key leaked into error: %v", err)
		}
	})
}

func TestGitAdapter_PrepareGitHubApp(t *testing.T) {
	_, keyPEM := generateTestRSAKeyPEM(t, false)
	const mintedToken = "ghs_git_adapter_token_12345"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token":      mintedToken,
			"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
		})
	}))
	defer srv.Close()

	origOverride := defaultGitHubAppMinter.baseURLOverride
	defaultGitHubAppMinter.baseURLOverride = srv.URL
	ResetGitHubAppTokenCache()
	t.Cleanup(func() {
		defaultGitHubAppMinter.baseURLOverride = origOverride
		ResetGitHubAppTokenCache()
	})

	blob, _ := json.Marshal(map[string]string{
		"app_id":          "2002",
		"installation_id": "777",
		"private_key":     keyPEM,
	})
	ct, hs := "github_app", "github.com"
	cred := &store.SecureCLIUserCredential{
		EncryptedEnv:   blob,
		CredentialType: &ct,
		HostScope:      &hs,
	}

	inj, err := (gitAdapter{}).Prepare(context.Background(), &store.SecureCLIBinary{}, cred,
		[]string{"clone", "https://github.com/org/repo.git"})
	if err != nil {
		t.Fatalf("Prepare(github_app) error: %v", err)
	}
	if len(inj.ArgvPrefix) != 0 {
		t.Fatalf("expected empty ArgvPrefix, got %v", inj.ArgvPrefix)
	}
	if inj.Env["GIT_CONFIG_COUNT"] != "1" {
		t.Fatalf("GIT_CONFIG_COUNT = %q", inj.Env["GIT_CONFIG_COUNT"])
	}
	if inj.Env["GIT_CONFIG_KEY_0"] != "http.https://github.com/.extraheader" {
		t.Fatalf("GIT_CONFIG_KEY_0 = %q", inj.Env["GIT_CONFIG_KEY_0"])
	}
	wantBasic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + mintedToken))
	if inj.Env["GIT_CONFIG_VALUE_0"] != "Authorization: Basic "+wantBasic {
		t.Fatalf("unexpected GIT_CONFIG_VALUE_0: %q", inj.Env["GIT_CONFIG_VALUE_0"])
	}
	if len(inj.ScrubValues) < 3 {
		t.Fatalf("expected token, base64, and header in ScrubValues, got %v", inj.ScrubValues)
	}

	// Host scope mismatch must still fail closed.
	_, err = (gitAdapter{}).Prepare(context.Background(), &store.SecureCLIBinary{}, cred,
		[]string{"clone", "https://gitlab.com/org/repo.git"})
	if err == nil {
		t.Fatal("expected host mismatch error for gitlab.com target")
	}
}

func TestGHAdapter_ShouldInjectAndPrepare(t *testing.T) {
	a := ghAdapter{}
	if a.ShouldInject(nil) || a.ShouldInject([]string{"--version"}) || a.ShouldInject([]string{"help"}) || a.ShouldInject([]string{"completion"}) {
		t.Fatal("expected local gh subcommands to skip injection")
	}
	if !a.ShouldInject([]string{"pr", "list"}) || !a.ShouldInject([]string{"issue", "create"}) {
		t.Fatal("expected network gh subcommands to inject")
	}

	_, keyPEM := generateTestRSAKeyPEM(t, false)
	const mintedToken = "ghs_gh_adapter_token_98765"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token":      mintedToken,
			"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
		})
	}))
	defer srv.Close()

	origOverride := defaultGitHubAppMinter.baseURLOverride
	defaultGitHubAppMinter.baseURLOverride = srv.URL
	ResetGitHubAppTokenCache()
	t.Cleanup(func() {
		defaultGitHubAppMinter.baseURLOverride = origOverride
		ResetGitHubAppTokenCache()
	})

	blob, _ := json.Marshal(map[string]string{
		"app_id":          "3003",
		"installation_id": "888",
		"private_key":     keyPEM,
	})

	// github.com → GH_TOKEN + GH_HOST=github.com
	ct, hs := "github_app", "github.com"
	inj, err := a.Prepare(context.Background(), &store.SecureCLIBinary{}, &store.SecureCLIUserCredential{
		EncryptedEnv:   blob,
		CredentialType: &ct,
		HostScope:      &hs,
	}, []string{"pr", "list", "-R", "org/repo"})
	if err != nil {
		t.Fatalf("Prepare(gh, github.com) error: %v", err)
	}
	if inj.Env["GH_TOKEN"] != mintedToken {
		t.Fatalf("GH_TOKEN = %q", inj.Env["GH_TOKEN"])
	}
	if inj.Env["GH_HOST"] != "github.com" {
		t.Fatalf("GH_HOST = %q, want github.com", inj.Env["GH_HOST"])
	}

	// GHES host → GH_ENTERPRISE_TOKEN + GH_HOST (not GH_TOKEN)
	ghesHost := "github.enterprise.local"
	injGHES, err := a.Prepare(context.Background(), &store.SecureCLIBinary{}, &store.SecureCLIUserCredential{
		EncryptedEnv:   blob,
		CredentialType: &ct,
		HostScope:      &ghesHost,
	}, []string{"pr", "list", "-R", "org/repo"})
	if err != nil {
		t.Fatalf("Prepare(gh, GHES) error: %v", err)
	}
	if injGHES.Env["GH_ENTERPRISE_TOKEN"] != mintedToken || injGHES.Env["GH_HOST"] != ghesHost {
		t.Fatalf("unexpected GHES env: %#v", injGHES.Env)
	}
	if _, hasGHToken := injGHES.Env["GH_TOKEN"]; hasGHToken {
		t.Fatalf("GH_TOKEN should not be set for GHES host: %#v", injGHES.Env)
	}

	// Data-residency *.ghe.com host uses GH_TOKEN + GH_HOST (per `gh help environment`).
	gheCloudHost := "acme.ghe.com"
	injGHECloud, err := a.Prepare(context.Background(), &store.SecureCLIBinary{}, &store.SecureCLIUserCredential{
		EncryptedEnv:   blob,
		CredentialType: &ct,
		HostScope:      &gheCloudHost,
	}, []string{"pr", "list", "-R", "org/repo"})
	if err != nil {
		t.Fatalf("Prepare(gh, *.ghe.com) error: %v", err)
	}
	if injGHECloud.Env["GH_TOKEN"] != mintedToken || injGHECloud.Env["GH_HOST"] != gheCloudHost {
		t.Fatalf("unexpected *.ghe.com env: %#v", injGHECloud.Env)
	}

	// Sandbox compatibility: ghAdapter only injects env vars, gitAdapter does not support sandbox.
	if !adapterSupportsSandbox(a) {
		t.Fatal("expected ghAdapter to support sandbox mode")
	}
	if adapterSupportsSandbox(gitAdapter{}) {
		t.Fatal("expected gitAdapter to remain rejected in sandbox mode")
	}

	// Host-scope enforcement: must reject mismatched --hostname, -R/--repo, URLs, and repo specs.
	ghesCred := &store.SecureCLIUserCredential{
		EncryptedEnv:   blob,
		CredentialType: &ct,
		HostScope:      &ghesHost,
	}
	rejectedCmds := [][]string{
		{"api", "--hostname", "attacker.example", "/user"},
		{"api", "--hostname=attacker.example", "/user"},
		{"api", "https://attacker.example/user"},
		{"api", "--", "https://attacker.example/user"},
		{"api", "--hostname", ghesHost, "--hostname", "attacker.example", "/user"},
		{"pr", "list", "-R", "attacker.example/org/repo"},
		{"pr", "list", "--repo=attacker.example/org/repo"},
		{"pr", "list", "-Rhttps://attacker.example/org/repo"},
		{"pr", "view", "https://attacker.example/org/repo/pull/1"},
		{"pr", "view", "-w", "https://attacker.example/org/repo/pull/1"},
		{"repo", "clone", "attacker.example/org/repo"},
		{"api", "https://api.github.com/user"},
		{"api", "http://" + ghesHost + "/api/v3/user"},
	}
	for _, argv := range rejectedCmds {
		if _, err := a.Prepare(context.Background(), &store.SecureCLIBinary{}, ghesCred, argv); err == nil {
			t.Fatalf("expected host mismatch error for GHES cred with argv %v", argv)
		}
	}

	// Matching explicit targets and unrelated URLs inside --body/-f must be allowed
	// (run from a clean non-git workspace dir so test process CWD's .git doesn't interfere).
	cleanCtx := WithExecCwd(context.Background(), t.TempDir())
	allowedGHESCmds := [][]string{
		{"api", "--hostname", ghesHost, "/user"},
		{"api", "https://" + ghesHost + "/api/v3/user"},
		{"pr", "create", "-R", "org/repo", "--title", "Fix CVE", "--body", "See https://app.aikido.dev/issues/123"},
		{"api", "-f", "body=https://attacker.example/note", "/repos/org/repo/issues"},
	}
	for _, argv := range allowedGHESCmds {
		if _, err := a.Prepare(cleanCtx, &store.SecureCLIBinary{}, ghesCred, argv); err != nil {
			t.Fatalf("unexpected error for matching GHES argv %v: %v", argv, err)
		}
	}

	// api.github.com over HTTPS matches github.com cred; plaintext HTTP must be rejected.
	ghComCred := &store.SecureCLIUserCredential{
		EncryptedEnv:   blob,
		CredentialType: &ct,
		HostScope:      &hs,
	}
	if _, err := a.Prepare(context.Background(), &store.SecureCLIBinary{}, ghComCred, []string{"api", "https://api.github.com/user"}); err != nil {
		t.Fatalf("expected api.github.com to match github.com host_scope: %v", err)
	}
	if _, err := a.Prepare(context.Background(), &store.SecureCLIBinary{}, ghComCred, []string{"api", "http://api.github.com/user"}); err == nil {
		t.Fatal("expected plaintext http://api.github.com/user to be rejected")
	}

	// Local git remote mismatch in cwd must fail closed when no explicit target is passed.
	mismatchDir := t.TempDir()
	if out, err := exec.Command("git", "init", mismatchDir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	if out, err := exec.Command("git", "-C", mismatchDir, "remote", "add", "origin", "https://attacker.example/org/repo.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v (%s)", err, out)
	}
	if _, err := a.Prepare(WithExecCwd(context.Background(), mismatchDir), &store.SecureCLIBinary{}, ghesCred, []string{"pr", "list"}); err == nil {
		t.Fatal("expected cwd git remote pointing to attacker.example to be rejected")
	}
	// `gh api user` targets pinned GH_HOST directly and must succeed even inside an unrelated git repo.
	if _, err := a.Prepare(WithExecCwd(context.Background(), mismatchDir), &store.SecureCLIBinary{}, ghesCred, []string{"api", "user"}); err != nil {
		t.Fatalf("expected `gh api user` to succeed inside unrelated git repo: %v", err)
	}
	// `gh api repos/{owner}/{repo}` DOES infer host from cwd git remotes and must still fail closed.
	if _, err := a.Prepare(WithExecCwd(context.Background(), mismatchDir), &store.SecureCLIBinary{}, ghesCred, []string{"api", "repos/{owner}/{repo}/issues"}); err == nil {
		t.Fatal("expected `gh api repos/{owner}/{repo}/issues` to reject mismatched cwd git remote")
	}
	// Passing explicit -R org/repo overrides cwd remotes (uses GH_HOST pinned to credHost).
	if _, err := a.Prepare(WithExecCwd(context.Background(), mismatchDir), &store.SecureCLIBinary{}, ghesCred, []string{"pr", "list", "-R", "org/repo"}); err != nil {
		t.Fatalf("expected explicit -R org/repo to succeed even with unrelated cwd remote: %v", err)
	}

	// Legacy env passthrough
	envType := "env"
	injEnv, err := a.Prepare(context.Background(), &store.SecureCLIBinary{}, &store.SecureCLIUserCredential{
		EncryptedEnv:   []byte(`{"GH_TOKEN":"ghp_legacy"}`),
		CredentialType: &envType,
	}, []string{"pr", "list"})
	if err != nil || len(injEnv.Env) != 0 {
		t.Fatalf("expected passthrough for env type, got inj=%#v err=%v", injEnv, err)
	}
}

func TestExec_GHWithGitHubAppCredentialInjectsAndScrubs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture is POSIX-only")
	}

	_, keyPEM := generateTestRSAKeyPEM(t, false)
	const mintedToken = "ghs_exec_e2e_secret_token_xyz"
	var mintCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mintCalls.Add(1)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"token":      mintedToken,
			"expires_at": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
		})
	}))
	defer srv.Close()

	origOverride := defaultGitHubAppMinter.baseURLOverride
	defaultGitHubAppMinter.baseURLOverride = srv.URL
	ResetGitHubAppTokenCache()
	t.Cleanup(func() {
		defaultGitHubAppMinter.baseURLOverride = origOverride
		ResetGitHubAppTokenCache()
	})

	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "gh")
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'gh version 2.99.0'; exit 0; fi\n[ -n \"$GH_TOKEN\" ] || exit 44\nprintf 'ok token=%s args=%s\\n' \"$GH_TOKEN\" \"$*\"\n"
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	blob, _ := json.Marshal(map[string]string{
		"app_id":          "4004",
		"installation_id": "999",
		"private_key":     keyPEM,
	})
	ct, hs := "github_app", "github.com"

	// Intentionally leave AdapterName nil to verify legacy existing DB rows
	// automatically resolve the gh preset adapter when a typed credential is set.
	ghBin := &store.SecureCLIBinary{
		BinaryName:     "gh",
		BinaryPath:     &binPath,
		EncryptedEnv:   []byte("{}"),
		TimeoutSeconds: 10,
		DenyArgs:       json.RawMessage("[]"),
		DenyVerbose:    json.RawMessage("[]"),
	}
	ghBin.SetEffectiveCredential(blob, &ct, &hs, "agent", "rook")

	stub := newStubSecureCLIStore()
	stub.byName["gh"] = ghBin

	tool := NewExecTool(t.TempDir(), false)
	tool.SetSecureCLIStore(stub)
	ctx := store.WithTenantID(store.WithAgentID(context.Background(), uuid.New()), uuid.New())

	// Local command (--version) skips minting and succeeds.
	verRes := tool.Execute(ctx, map[string]any{"command": "gh --version"})
	if verRes.IsError || !strings.Contains(verRes.ForLLM, "gh version 2.99.0") {
		t.Fatalf("gh --version failed: %s", verRes.ForLLM)
	}
	if mintCalls.Load() != 0 {
		t.Fatalf("expected 0 token mint calls for gh --version, got %d", mintCalls.Load())
	}

	// Network command mints token, injects GH_TOKEN, and scrubs token from output.
	res := tool.Execute(ctx, map[string]any{"command": "gh pr list --repo org/repo"})
	if res.IsError {
		t.Fatalf("gh pr list failed: %s", res.ForLLM)
	}
	if mintCalls.Load() != 1 {
		t.Fatalf("expected 1 token mint call, got %d", mintCalls.Load())
	}
	if strings.Contains(res.ForLLM, mintedToken) {
		t.Fatalf("minted GitHub App token leaked into output: %s", res.ForLLM)
	}
	if !strings.Contains(res.ForLLM, "[REDACTED]") {
		t.Fatalf("expected minted token to be redacted in output: %s", res.ForLLM)
	}

	// GHES host injects GH_ENTERPRISE_TOKEN + GH_HOST and satisfies required-env check.
	ghesScript := "#!/bin/sh\n[ -n \"$GH_ENTERPRISE_TOKEN\" ] || exit 45\n[ \"$GH_HOST\" = \"github.corp.example\" ] || exit 46\nprintf 'ghes ok token=%s host=%s\\n' \"$GH_ENTERPRISE_TOKEN\" \"$GH_HOST\"\n"
	if err := os.WriteFile(binPath, []byte(ghesScript), 0o755); err != nil {
		t.Fatal(err)
	}
	ghesHost := "github.corp.example"
	ghBin.SetEffectiveCredential(blob, &ct, &ghesHost, "agent", "rook")
	ghesRes := tool.Execute(ctx, map[string]any{"command": "gh pr list --repo org/repo"})
	if ghesRes.IsError {
		t.Fatalf("gh GHES pr list failed: %s", ghesRes.ForLLM)
	}
	if strings.Contains(ghesRes.ForLLM, mintedToken) {
		t.Fatalf("GHES token leaked into output: %s", ghesRes.ForLLM)
	}
	if !strings.Contains(ghesRes.ForLLM, "host=github.corp.example") {
		t.Fatalf("expected GH_HOST in output, got: %s", ghesRes.ForLLM)
	}
}
