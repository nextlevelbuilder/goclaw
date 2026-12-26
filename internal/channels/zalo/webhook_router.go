package zalo

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// WebhookPathPrefix is the HTTP path prefix mounted on the gateway mux for
	// Zalo Bot API webhooks: POST /zalo/webhook/{instance}.
	WebhookPathPrefix = "/zalo/webhook/"

	maxWebhookBodyBytes = 1 << 20 // 1 MiB
)

var globalWebhookRouter = NewWebhookRouter()

// WebhookRouter returns the process-wide Zalo webhook router shared across all
// Zalo channel instances.
func WebhookRouter() *Router {
	return globalWebhookRouter
}

// Router multiplexes incoming Zalo Bot API webhook requests by instance name
// (POST /zalo/webhook/{instance}).
type Router struct {
	mu         sync.RWMutex
	channels   map[string]*Channel
	routeTaken atomic.Bool
}

// NewWebhookRouter creates a new detached Zalo webhook router.
func NewWebhookRouter() *Router {
	return &Router{
		channels: make(map[string]*Channel),
	}
}

// ClaimWebhookRoute idempotently claims the shared webhook route for mounting
// on the gateway mux. Only the first caller receives (WebhookPathPrefix, r);
// subsequent callers receive ("", nil).
func (r *Router) ClaimWebhookRoute() (string, http.Handler) {
	if !r.routeTaken.CompareAndSwap(false, true) {
		return "", nil
	}
	return WebhookPathPrefix, r
}

// Register binds an instance name to a Zalo Channel.
func (r *Router) Register(instance string, ch *Channel) {
	if instance == "" || ch == nil {
		return
	}
	r.mu.Lock()
	r.channels[instance] = ch
	r.mu.Unlock()
}

// Unregister removes an instance binding if it still points to ch.
func (r *Router) Unregister(instance string, ch *Channel) {
	if instance == "" {
		return
	}
	r.mu.Lock()
	if cur, ok := r.channels[instance]; ok && (ch == nil || cur == ch) {
		delete(r.channels, instance)
	}
	r.mu.Unlock()
}

func (r *Router) lookup(instance string) *Channel {
	r.mu.RLock()
	ch := r.channels[instance]
	r.mu.RUnlock()
	return ch
}

// ServeHTTP handles POST /zalo/webhook/{instance}.
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	instance := strings.TrimPrefix(req.URL.Path, WebhookPathPrefix)
	if instance == "" || strings.Contains(instance, "/") {
		http.NotFound(w, req)
		return
	}

	ch := r.lookup(instance)
	if ch == nil {
		http.NotFound(w, req)
		return
	}

	gotSecret := req.Header.Get("X-Bot-Api-Secret-Token")
	if ch.webhookSecret == "" || subtle.ConstantTimeCompare([]byte(gotSecret), []byte(ch.webhookSecret)) != 1 {
		slog.Warn("security.zalo_webhook_bad_secret", "instance", instance)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	body, err := io.ReadAll(io.LimitReader(req.Body, maxWebhookBodyBytes))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	var envelope struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	var update zaloUpdate
	rawUpdate := body
	if len(envelope.Result) > 0 && string(envelope.Result) != "null" {
		rawUpdate = envelope.Result
	}
	if err := json.Unmarshal(rawUpdate, &update); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))

	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("zalo webhook processUpdate panic", "instance", instance, "panic", rec)
			}
		}()
		ch.processUpdate(update)
	}()
}
