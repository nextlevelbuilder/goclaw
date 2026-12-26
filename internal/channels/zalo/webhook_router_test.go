package zalo

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/config"
)

func TestNew_WebhookSecretValidation(t *testing.T) {
	mb := bus.New()

	tests := []struct {
		name        string
		cfg         config.ZaloConfig
		wantPolling bool
	}{
		{
			name: "polling mode without secret is valid",
			cfg:  config.ZaloConfig{Token: "tok"},
		},
		{
			name:        "webhook_url without secret falls back to polling",
			cfg:         config.ZaloConfig{Token: "tok", WebhookURL: "https://example.com"},
			wantPolling: true,
		},
		{
			name:        "webhook_secret too short (<8 bytes) falls back to polling",
			cfg:         config.ZaloConfig{Token: "tok", WebhookURL: "https://example.com", WebhookSecret: "1234567"},
			wantPolling: true,
		},
		{
			name:        "webhook_secret too long (>256 bytes) falls back to polling",
			cfg:         config.ZaloConfig{Token: "tok", WebhookURL: "https://example.com", WebhookSecret: strings.Repeat("a", 257)},
			wantPolling: true,
		},
		{
			name: "webhook_secret 8 bytes is valid",
			cfg:  config.ZaloConfig{Token: "tok", WebhookURL: "https://example.com", WebhookSecret: "12345678"},
		},
		{
			name: "webhook_secret 256 bytes is valid",
			cfg:  config.ZaloConfig{Token: "tok", WebhookURL: "https://example.com", WebhookSecret: strings.Repeat("a", 256)},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch, err := New(tc.cfg, mb, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			wantURL := tc.cfg.WebhookURL
			if tc.wantPolling {
				wantURL = ""
			}
			if ch.webhookURL != wantURL {
				t.Errorf("webhookURL = %q, want %q", ch.webhookURL, wantURL)
			}
		})
	}
}

func TestStartStop_InvalidWebhookSecretPollsAndStopsTwice(t *testing.T) {
	var setWebhookCalls, getUpdatesCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":"bot-1","display_name":"ZaloBot"}}`))
		case strings.HasSuffix(r.URL.Path, "/setWebhook"):
			setWebhookCalls.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			getUpdatesCalls.Add(1)
			time.Sleep(5 * time.Millisecond)
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
		}
	}))
	defer srv.Close()
	swapAPIBase(t, srv.URL)

	ch, err := New(config.ZaloConfig{Token: "tok", WebhookURL: "https://bot.example.com"}, bus.New(), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch.SetName("zalo-fallback")
	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); getUpdatesCalls.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if getUpdatesCalls.Load() == 0 {
		t.Error("expected polling when webhook_secret is missing")
	}
	if got := setWebhookCalls.Load(); got != 0 {
		t.Errorf("setWebhook calls = %d, want 0", got)
	}
	for range 2 {
		if err := ch.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	}
}

func TestStartStop_WebhookMode_CallsSetWebhookAndNoPolling(t *testing.T) {
	var mu sync.Mutex
	var setWebhookBody map[string]any
	var setWebhookCalls, getUpdatesCalls, deleteWebhookCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":"bot-1","display_name":"ZaloBot"}}`))
		case strings.HasSuffix(r.URL.Path, "/setWebhook"):
			setWebhookCalls.Add(1)
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			_ = json.Unmarshal(raw, &setWebhookBody)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":{"url":"https://bot.example.com/zalo/webhook/zalo-prod","verification":{"ok":true}}}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			getUpdatesCalls.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
		case strings.HasSuffix(r.URL.Path, "/deleteWebhook"):
			deleteWebhookCalls.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	swapAPIBase(t, srv.URL)

	mb := bus.New()
	ch, err := New(config.ZaloConfig{
		Token:         "tok",
		DMPolicy:      "open",
		WebhookURL:    "https://bot.example.com/",
		WebhookSecret: "super-secret-123",
	}, mb, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch.SetName("zalo-prod")

	// Verify Channel implements channels.WebhookChannel.
	var _ channels.WebhookChannel = ch

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if got := setWebhookCalls.Load(); got != 1 {
		t.Fatalf("setWebhook calls = %d, want 1", got)
	}
	mu.Lock()
	gotURL, _ := setWebhookBody["url"].(string)
	gotSecret, _ := setWebhookBody["secret_token"].(string)
	mu.Unlock()

	wantURL := "https://bot.example.com/zalo/webhook/zalo-prod"
	if gotURL != wantURL {
		t.Errorf("setWebhook url = %q, want %q", gotURL, wantURL)
	}
	if gotSecret != "super-secret-123" {
		t.Errorf("setWebhook secret_token = %q, want %q", gotSecret, "super-secret-123")
	}

	// Give any stray goroutine a moment and verify getUpdates is never called.
	time.Sleep(30 * time.Millisecond)
	if got := getUpdatesCalls.Load(); got != 0 {
		t.Errorf("getUpdates calls = %d, want 0 in webhook mode", got)
	}

	// Stop unregisters from router without calling deleteWebhook.
	if err := ch.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := deleteWebhookCalls.Load(); got != 0 {
		t.Errorf("deleteWebhook calls = %d, want 0 on Stop", got)
	}

	// After Stop, POST to the instance should return 404.
	req := httptest.NewRequest(http.MethodPost, "/zalo/webhook/zalo-prod", bytes.NewBufferString(`{"event_name":"message.text.received"}`))
	req.Header.Set("X-Bot-Api-Secret-Token", "super-secret-123")
	rec := httptest.NewRecorder()
	WebhookRouter().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("after Stop, status = %d, want 404", rec.Code)
	}
}

func TestStart_WebhookMode_VerificationFailedIsNonFatal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":"bot-1","display_name":"ZaloBot"}}`))
		case strings.HasSuffix(r.URL.Path, "/setWebhook"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"url":"https://bot.example.com/zalo/webhook/zalo-verify","verification":{"ok":false,"outcome":"http_error","status_code":502,"hint":"upstream bad gateway"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	swapAPIBase(t, srv.URL)

	mb := bus.New()
	ch, err := New(config.ZaloConfig{
		Token:         "tok",
		DMPolicy:      "open",
		WebhookURL:    "https://bot.example.com",
		WebhookSecret: "super-secret-123",
	}, mb, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch.SetName("zalo-verify")

	if err := ch.Start(context.Background()); err != nil {
		t.Fatalf("Start should be non-fatal on verification.ok=false, got: %v", err)
	}
	t.Cleanup(func() { _ = ch.Stop(context.Background()) })

	if !ch.IsRunning() {
		t.Error("expected channel to be running even when verification.ok=false")
	}
	detail := ch.HealthSnapshot().Detail
	for _, want := range []string{"http_error", "status=502", "upstream bad gateway"} {
		if !strings.Contains(detail, want) {
			t.Errorf("HealthSnapshot().Detail = %q, want substring %q", detail, want)
		}
	}
}

func TestStart_PollingMode_CallsDeleteWebhookAndPolls(t *testing.T) {
	var deleteWebhookCalls, getUpdatesCalls atomic.Int32
	polled := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":"bot-1","display_name":"ZaloBot"}}`))
		case strings.HasSuffix(r.URL.Path, "/deleteWebhook"):
			deleteWebhookCalls.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			if getUpdatesCalls.Add(1) == 1 {
				select {
				case polled <- struct{}{}:
				default:
				}
			}
			_, _ = w.Write([]byte(`{"ok":false,"error_code":408,"description":"timeout"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	swapAPIBase(t, srv.URL)

	mb := bus.New()
	ch, err := New(config.ZaloConfig{
		Token:    "tok",
		DMPolicy: "open",
	}, mb, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := ch.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = ch.Stop(context.Background()) }()

	if got := deleteWebhookCalls.Load(); got != 1 {
		t.Errorf("deleteWebhook calls = %d, want 1", got)
	}

	select {
	case <-polled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for getUpdates in polling mode")
	}
}

func TestWebhookRouter_RoutingAuthAndDispatch(t *testing.T) {
	router := NewWebhookRouter()

	// ClaimWebhookRoute is idempotent (first caller wins).
	path1, h1 := router.ClaimWebhookRoute()
	if path1 != WebhookPathPrefix || h1 == nil {
		t.Fatalf("first ClaimWebhookRoute = (%q, %v), want (%q, non-nil)", path1, h1, WebhookPathPrefix)
	}
	path2, h2 := router.ClaimWebhookRoute()
	if path2 != "" || h2 != nil {
		t.Fatalf("second ClaimWebhookRoute = (%q, %v), want (\"\", nil)", path2, h2)
	}

	// Mount on a mux BEFORE registering instances (dynamic post-mount registration).
	mux := http.NewServeMux()
	mux.Handle(path1, h1)

	// Mock server for image download.
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("fake-png-bytes"))
	}))
	defer imgSrv.Close()

	mb1 := bus.New()
	ch1, err := New(config.ZaloConfig{
		Token:         "tok1",
		DMPolicy:      "open",
		WebhookURL:    "https://bot.example.com",
		WebhookSecret: "secret-instance-1",
	}, mb1, nil)
	if err != nil {
		t.Fatalf("New ch1: %v", err)
	}
	ch1.SetName("inst-1")
	ch1.SetRunning(true)

	mb2 := bus.New()
	ch2, err := New(config.ZaloConfig{
		Token:         "tok2",
		DMPolicy:      "allowlist",
		AllowFrom:     []string{"allowed-user"},
		WebhookURL:    "https://bot.example.com",
		WebhookSecret: "secret-instance-2",
	}, mb2, nil)
	if err != nil {
		t.Fatalf("New ch2: %v", err)
	}
	ch2.SetName("inst-2")
	ch2.SetRunning(true)

	// Register after mux mount.
	router.Register("inst-1", ch1)
	router.Register("inst-2", ch2)

	// 1. Unknown instance → 404.
	req := httptest.NewRequest(http.MethodPost, "/zalo/webhook/no-such-bot", bytes.NewBufferString(`{}`))
	req.Header.Set("X-Bot-Api-Secret-Token", "secret-instance-1")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown instance status = %d, want 404", rec.Code)
	}

	// 2. Missing secret → 403.
	req = httptest.NewRequest(http.MethodPost, "/zalo/webhook/inst-1", bytes.NewBufferString(`{}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("missing secret status = %d, want 403", rec.Code)
	}

	// 3. Wrong secret → 403.
	req = httptest.NewRequest(http.MethodPost, "/zalo/webhook/inst-1", bytes.NewBufferString(`{}`))
	req.Header.Set("X-Bot-Api-Secret-Token", "wrong-secret")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("wrong secret status = %d, want 403", rec.Code)
	}

	// 4. Invalid JSON → 400.
	req = httptest.NewRequest(http.MethodPost, "/zalo/webhook/inst-1", bytes.NewBufferString(`{broken-json`))
	req.Header.Set("X-Bot-Api-Secret-Token", "secret-instance-1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid JSON status = %d, want 400", rec.Code)
	}

	// 5. Valid text update wrapped in Zalo API envelope to inst-1 → 200 and dispatched to mb1.
	textPayload := `{"ok":true,"result":{"event_name":"message.text.received","message":{"message_id":"m1","text":"hello webhook","from":{"id":"u1","display_name":"Alice"},"chat":{"id":"c1","chat_type":"PRIVATE"}}}}`
	req = httptest.NewRequest(http.MethodPost, "/zalo/webhook/inst-1", bytes.NewBufferString(textPayload))
	req.Header.Set("X-Bot-Api-Secret-Token", "secret-instance-1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("text update status = %d, want 200", rec.Code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	msg, ok := mb1.ConsumeInbound(ctx)
	if !ok {
		t.Fatal("expected inbound text message on mb1")
	}
	if msg.Content != "hello webhook" || msg.ChatID != "c1" || msg.SenderID != "u1" {
		t.Errorf("unexpected inbound text msg: %+v", msg)
	}

	// 6. Valid image update (flat fallback) to inst-1 → 200 and dispatched to mb1.
	imgPayload := `{"event_name":"message.image.received","message":{"message_id":"m2","photo":"` + imgSrv.URL + `/pic.png","caption":"look","from":{"id":"u1","display_name":"Alice"},"chat":{"id":"c1","chat_type":"PRIVATE"}}}`
	req = httptest.NewRequest(http.MethodPost, "/zalo/webhook/inst-1", bytes.NewBufferString(imgPayload))
	req.Header.Set("X-Bot-Api-Secret-Token", "secret-instance-1")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("image update status = %d, want 200", rec.Code)
	}

	msgImg, ok := mb1.ConsumeInbound(ctx)
	if !ok {
		t.Fatal("expected inbound image message on mb1")
	}
	if !strings.Contains(msgImg.Content, "look") || len(msgImg.Media) == 0 {
		t.Errorf("unexpected inbound image msg: content=%q media=%v", msgImg.Content, msgImg.Media)
	}

	// 7. Multi-instance + dm_policy allowlist on inst-2: blocked user dropped, allowed user delivered.
	blockedPayload := `{"event_name":"message.text.received","message":{"message_id":"m3","text":"blocked","from":{"id":"stranger","display_name":"Stranger"},"chat":{"id":"c2","chat_type":"PRIVATE"}}}`
	req = httptest.NewRequest(http.MethodPost, "/zalo/webhook/inst-2", bytes.NewBufferString(blockedPayload))
	req.Header.Set("X-Bot-Api-Secret-Token", "secret-instance-2")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("blocked user update status = %d, want 200", rec.Code)
	}

	allowedPayload := `{"event_name":"message.text.received","message":{"message_id":"m4","text":"welcome","from":{"id":"allowed-user","display_name":"Bob"},"chat":{"id":"c3","chat_type":"PRIVATE"}}}`
	req = httptest.NewRequest(http.MethodPost, "/zalo/webhook/inst-2", bytes.NewBufferString(allowedPayload))
	req.Header.Set("X-Bot-Api-Secret-Token", "secret-instance-2")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed user update status = %d, want 200", rec.Code)
	}

	msg2, ok := mb2.ConsumeInbound(ctx)
	if !ok {
		t.Fatal("expected inbound message on mb2 for allowed user")
	}
	if msg2.Content != "welcome" || msg2.SenderID != "allowed-user" {
		t.Errorf("unexpected inbound msg on mb2: %+v", msg2)
	}
}
