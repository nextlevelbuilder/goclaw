package tools

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// maxGitHubAppKeyBytes caps PEM private key input size to prevent memory
	// abuse while easily accommodating 4096-bit RSA keys (~3.2 KiB).
	maxGitHubAppKeyBytes = 64 * 1024

	// githubAppTokenRefreshMargin triggers proactive re-minting before GitHub's
	// 1-hour installation token expiry so long git/gh commands do not race expiry.
	githubAppTokenRefreshMargin = 5 * time.Minute

	// githubAppDefaultTokenTTL is used if GitHub omits or returns an unparseable
	// expires_at timestamp.
	githubAppDefaultTokenTTL = 50 * time.Minute

	// githubAppHTTPTimeout bounds the token-exchange HTTP round-trip.
	githubAppHTTPTimeout = 15 * time.Second
)

var (
	// ErrGitHubAppInvalid indicates invalid non-key GitHub App credential fields
	// (such as app_id or installation_id).
	ErrGitHubAppInvalid = errors.New("invalid GitHub App credential")

	// ErrGitHubAppKeyInvalid indicates an invalid, non-RSA, or encrypted PEM
	// private key for a GitHub App credential.
	ErrGitHubAppKeyInvalid = errors.New("invalid GitHub App private key")
)

type githubAppBlob struct {
	AppID          string `json:"app_id"`
	InstallationID string `json:"installation_id"`
	PrivateKey     string `json:"private_key"`
}

// ValidateGitHubAppConfig validates app_id, installation_id, and an unencrypted
// RSA PEM private key (PKCS#1 or PKCS#8). Called at HTTP save time and again as
// defense-in-depth before minting an installation token.
func ValidateGitHubAppConfig(appID, installationID, privateKeyPEM string) error {
	if err := validateGitHubAppID(appID); err != nil {
		return err
	}
	if err := validateGitHubInstallationID(installationID); err != nil {
		return err
	}
	if _, err := parseGitHubAppPrivateKey(privateKeyPEM); err != nil {
		return err
	}
	return nil
}

func validateGitHubAppID(appID string) error {
	id := strings.TrimSpace(appID)
	if id == "" {
		return fmt.Errorf("%w: app_id is empty", ErrGitHubAppInvalid)
	}
	if len(id) > 128 {
		return fmt.Errorf("%w: app_id exceeds 128 characters", ErrGitHubAppInvalid)
	}
	for _, r := range id {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !isAlphaNum && r != '.' && r != '_' && r != '-' {
			return fmt.Errorf("%w: app_id contains invalid characters", ErrGitHubAppInvalid)
		}
	}
	return nil
}

func validateGitHubInstallationID(installationID string) error {
	id := strings.TrimSpace(installationID)
	if id == "" {
		return fmt.Errorf("%w: installation_id is empty", ErrGitHubAppInvalid)
	}
	if len(id) > 32 {
		return fmt.Errorf("%w: installation_id exceeds 32 digits", ErrGitHubAppInvalid)
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return fmt.Errorf("%w: installation_id must contain only digits", ErrGitHubAppInvalid)
		}
	}
	return nil
}

func parseGitHubAppPrivateKey(pemStr string) (*rsa.PrivateKey, error) {
	normalized := strings.ReplaceAll(pemStr, "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return nil, fmt.Errorf("%w: private_key is empty", ErrGitHubAppKeyInvalid)
	}
	if len(normalized) > maxGitHubAppKeyBytes {
		return nil, fmt.Errorf("%w: private_key exceeds maximum size", ErrGitHubAppKeyInvalid)
	}
	block, _ := pem.Decode([]byte(normalized))
	if block == nil {
		return nil, fmt.Errorf("%w: no PEM block found", ErrGitHubAppKeyInvalid)
	}
	if strings.Contains(strings.ToUpper(block.Type), "ENCRYPTED") ||
		strings.Contains(strings.ToUpper(block.Headers["Proc-Type"]), "ENCRYPTED") {
		return nil, fmt.Errorf("%w: encrypted private keys are not supported", ErrGitHubAppKeyInvalid)
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: expected PKCS#1 or PKCS#8 RSA private key", ErrGitHubAppKeyInvalid)
	}
	rsaKey, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%w: GitHub App private key must be RSA", ErrGitHubAppKeyInvalid)
	}
	return rsaKey, nil
}

func decodeGitHubAppBlob(blob []byte) (*githubAppBlob, *rsa.PrivateKey, error) {
	if len(blob) == 0 {
		return nil, nil, fmt.Errorf("%w: empty github_app blob", ErrGitHubAppInvalid)
	}
	var cfg githubAppBlob
	if err := json.Unmarshal(blob, &cfg); err != nil {
		return nil, nil, fmt.Errorf("decode github_app blob: %w", err)
	}
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	cfg.InstallationID = strings.TrimSpace(cfg.InstallationID)
	cfg.PrivateKey = strings.ReplaceAll(cfg.PrivateKey, "\r\n", "\n")

	if err := validateGitHubAppID(cfg.AppID); err != nil {
		return nil, nil, err
	}
	if err := validateGitHubInstallationID(cfg.InstallationID); err != nil {
		return nil, nil, err
	}
	key, err := parseGitHubAppPrivateKey(cfg.PrivateKey)
	if err != nil {
		return nil, nil, err
	}
	return &cfg, key, nil
}

// signGitHubAppJWT constructs an RS256 JWT accepted by GitHub's App API
// (POST /app/installations/{installation_id}/access_tokens).
func signGitHubAppJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	headerJSON := `{"alg":"RS256","typ":"JWT"}`
	payloadBytes, err := json.Marshal(struct {
		IAT int64  `json:"iat"`
		EXP int64  `json:"exp"`
		ISS string `json:"iss"`
	}{
		IAT: now.Add(-60 * time.Second).Unix(),
		EXP: now.Add(9 * time.Minute).Unix(),
		ISS: appID,
	})
	if err != nil {
		return "", fmt.Errorf("encode jwt claims: %w", err)
	}

	signingInput := base64.RawURLEncoding.EncodeToString([]byte(headerJSON)) +
		"." + base64.RawURLEncoding.EncodeToString(payloadBytes)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign jwt: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

type cachedGitHubAppToken struct {
	token     string
	expiresAt time.Time
}

type githubAppTokenMinter struct {
	mu              sync.Mutex
	cache           map[string]cachedGitHubAppToken
	client          *http.Client
	nowFn           func() time.Time
	baseURLOverride string // test hook; empty in production
}

func newGitHubAppTokenMinter() *githubAppTokenMinter {
	return &githubAppTokenMinter{
		cache: make(map[string]cachedGitHubAppToken),
		client: &http.Client{
			Timeout: githubAppHTTPTimeout,
			// Never follow redirects when sending a Bearer JWT so a redirect
			// cannot leak the signed App JWT to an unexpected host.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		nowFn: time.Now,
	}
}

var defaultGitHubAppMinter = newGitHubAppTokenMinter()

// ResetGitHubAppTokenCache clears all cached installation access tokens.
// Called when SecureCLI credentials are updated or deleted so rotated keys take
// effect immediately.
func ResetGitHubAppTokenCache() {
	defaultGitHubAppMinter.reset()
}

func (m *githubAppTokenMinter) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.cache)
}

func (m *githubAppTokenMinter) endpointFor(host, installationID string) string {
	if m.baseURLOverride != "" {
		return strings.TrimRight(m.baseURLOverride, "/") + "/app/installations/" + installationID + "/access_tokens"
	}
	if strings.EqualFold(host, "github.com") {
		return "https://api.github.com/app/installations/" + installationID + "/access_tokens"
	}
	if strings.HasSuffix(strings.ToLower(host), ".ghe.com") {
		return "https://api." + host + "/app/installations/" + installationID + "/access_tokens"
	}
	return "https://" + host + "/api/v3/app/installations/" + installationID + "/access_tokens"
}

func githubAppCacheKey(host, appID, installationID, privateKeyPEM string) string {
	keySum := sha256.Sum256([]byte(privateKeyPEM))
	full := sha256.Sum256([]byte(host + "\x00" + appID + "\x00" + installationID + "\x00" + hex.EncodeToString(keySum[:])))
	return hex.EncodeToString(full[:])
}

func (m *githubAppTokenMinter) mint(ctx context.Context, host string, blob []byte) (string, error) {
	cfg, rsaKey, err := decodeGitHubAppBlob(blob)
	if err != nil {
		return "", err
	}

	now := m.nowFn()
	cacheKey := githubAppCacheKey(host, cfg.AppID, cfg.InstallationID, cfg.PrivateKey)

	m.mu.Lock()
	if cached, ok := m.cache[cacheKey]; ok && now.Add(githubAppTokenRefreshMargin).Before(cached.expiresAt) {
		tok := cached.token
		m.mu.Unlock()
		return tok, nil
	}
	m.mu.Unlock()

	jwtToken, err := signGitHubAppJWT(cfg.AppID, rsaKey, now)
	if err != nil {
		return "", err
	}

	endpoint := m.endpointFor(host, cfg.InstallationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", fmt.Errorf("github app token request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+jwtToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "goclaw-credential-adapter")

	resp, err := m.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("github app token exchange failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", fmt.Errorf("github app token response read failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &errBody) == nil && strings.TrimSpace(errBody.Message) != "" {
			return "", fmt.Errorf("github app token exchange returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(errBody.Message))
		}
		return "", fmt.Errorf("github app token exchange returned HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode github app token response: %w", err)
	}
	if err := validateTokenShape(parsed.Token); err != nil {
		return "", fmt.Errorf("github app returned invalid token: %w", err)
	}

	expiresAt := now.Add(githubAppDefaultTokenTTL)
	if parsed.ExpiresAt != "" {
		if ts, parseErr := time.Parse(time.RFC3339, parsed.ExpiresAt); parseErr == nil {
			expiresAt = ts
		}
	}

	m.mu.Lock()
	// Prune expired entries opportunistically so the cache stays bounded.
	for k, v := range m.cache {
		if !now.Before(v.expiresAt) {
			delete(m.cache, k)
		}
	}
	m.cache[cacheKey] = cachedGitHubAppToken{
		token:     parsed.Token,
		expiresAt: expiresAt,
	}
	m.mu.Unlock()

	return parsed.Token, nil
}

func mintGitHubAppToken(ctx context.Context, host string, blob []byte) (string, error) {
	return defaultGitHubAppMinter.mint(ctx, host, blob)
}
