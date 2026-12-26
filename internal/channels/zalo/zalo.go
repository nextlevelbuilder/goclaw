// Package zalo implements the Zalo OA Bot channel.
// Ported from OpenClaw TS extensions/zalo/.
//
// Zalo Bot API: https://bot-api.zaloplatforms.com
// DMs and groups (the bot only receives group messages that @mention it or
// reply to it), text limit 2000 chars, polling + webhook modes.
package zalo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/store"
	"github.com/nextlevelbuilder/goclaw/internal/systemmessages"
)

const (
	defaultPollTimeout  = 30
	maxTextLength       = 2000
	defaultMediaMaxMB   = 5
	pollErrorBackoff    = 5 * time.Second
	pairingDebounce     = 60 * time.Second
	pollTimeoutHeadroom = 7 * time.Second
)

// apiBase is the Zalo Bot API root. Declared as a variable so tests can
// override it with an httptest.NewServer URL.
var apiBase = "https://bot-api.zaloplatforms.com"

// Channel connects to the Zalo OA Bot API.
type Channel struct {
	*channels.BaseChannel
	token         string
	webhookURL    string
	webhookSecret string
	dmPolicy      string
	groupPolicy   string
	mediaMaxMB    int
	blockReply    *bool
	chatBehavior  *config.ChatBehaviorConfig
	stopCh        chan struct{}
	stopOnce      sync.Once
	client        *http.Client
	pollClient    *http.Client
	// webhookSecretRejected: webhook_url was set but the secret is unusable.
	webhookSecretRejected bool
	// pairingService, pairingDebounce are inherited from channels.BaseChannel.
}

// New creates a new Zalo channel.
func New(cfg config.ZaloConfig, msgBus *bus.MessageBus, pairingSvc store.PairingStore) (*Channel, error) {
	if cfg.Token == "" {
		return nil, fmt.Errorf("zalo token is required")
	}

	// An unusable secret must not stop instances that already had webhook_url
	// saved while it was ignored: they keep polling.
	webhookURL := strings.TrimSpace(cfg.WebhookURL)
	secretRejected := webhookURL != "" && (len(cfg.WebhookSecret) < 8 || len(cfg.WebhookSecret) > 256)
	if secretRejected {
		webhookURL = ""
	}

	base := channels.NewBaseChannel("zalo", msgBus, cfg.AllowFrom)
	base.ValidatePolicy(cfg.DMPolicy, cfg.GroupPolicy)

	dmPolicy := cfg.DMPolicy
	if dmPolicy == "" {
		dmPolicy = "pairing" // TS default
	}
	// Groups default to pairing, not open: a group must be approved once on
	// the Nodes page before the bot answers in it.
	groupPolicy := cfg.GroupPolicy
	if groupPolicy == "" {
		groupPolicy = "pairing"
	}

	mediaMax := cfg.MediaMaxMB
	if mediaMax <= 0 {
		mediaMax = defaultMediaMaxMB
	}

	ch := &Channel{
		BaseChannel:   base,
		token:         cfg.Token,
		webhookURL:    webhookURL,
		webhookSecret: cfg.WebhookSecret,
		dmPolicy:      dmPolicy,
		groupPolicy:   groupPolicy,
		mediaMaxMB:    mediaMax,
		blockReply:    cfg.BlockReply,
		chatBehavior:  cfg.ChatBehavior,
		stopCh:        make(chan struct{}),
		client:        &http.Client{Timeout: 60 * time.Second},
		pollClient:    &http.Client{Timeout: 0},

		webhookSecretRejected: secretRejected,
	}
	ch.SetPairingService(pairingSvc)
	return ch, nil
}

// WebhookHandler implements channels.WebhookChannel.
func (c *Channel) WebhookHandler() (string, http.Handler) {
	if c.webhookURL == "" {
		return "", nil
	}
	return WebhookRouter().ClaimWebhookRoute()
}

// BlockReplyEnabled returns the per-channel block_reply override (nil = inherit gateway default).
func (c *Channel) BlockReplyEnabled() *bool { return c.blockReply }

// ChatBehaviorConfig returns the per-channel chat_behavior override.
func (c *Channel) ChatBehaviorConfig() *config.ChatBehaviorConfig { return c.chatBehavior }

// Start begins receiving Zalo updates in either webhook or polling mode.
func (c *Channel) Start(ctx context.Context) error {
	// Validate token
	info, err := c.getMe()
	if err != nil {
		return fmt.Errorf("zalo getMe failed: %w", err)
	}
	slog.Info("zalo bot connected", "bot_id", info.ID, "bot_name", info.Name)

	if c.webhookURL != "" {
		fullURL := strings.TrimRight(c.webhookURL, "/") + WebhookPathPrefix + c.Name()
		slog.Info("starting zalo bot (webhook mode)", "instance", c.Name(), "webhook_url", fullURL)

		WebhookRouter().Register(c.Name(), c)
		res, err := c.setWebhook(fullURL, c.webhookSecret)
		if err != nil {
			WebhookRouter().Unregister(c.Name(), c)
			return fmt.Errorf("zalo setWebhook failed: %w", err)
		}
		if res != nil && res.Verification != nil && !res.Verification.OK {
			detail := res.Verification.detail()
			slog.Warn("zalo setWebhook verification failed",
				"instance", c.Name(),
				"outcome", res.Verification.Outcome,
				"status_code", res.Verification.StatusCode,
				"hint", res.Verification.Hint,
				"detail", detail,
			)
			c.MarkFailed("Zalo webhook verification failed", detail, channels.ChannelFailureKindNetwork, true)
		}

		c.SetRunning(true)
		return nil
	}

	if c.webhookSecretRejected {
		slog.Warn("zalo webhook_url ignored: webhook_secret must be between 8 and 256 bytes, falling back to polling", "instance", c.Name())
	}
	slog.Info("starting zalo bot (polling mode)", "instance", c.Name())
	if err := c.deleteWebhook(); err != nil {
		slog.Warn("zalo deleteWebhook failed (continuing with polling)", "instance", c.Name(), "error", err)
	}

	c.SetRunning(true)

	go c.pollLoop(ctx)

	return nil
}

// Stop shuts down the Zalo bot.
func (c *Channel) Stop(_ context.Context) error {
	slog.Info("stopping zalo bot", "instance", c.Name())
	if c.webhookURL != "" {
		WebhookRouter().Unregister(c.Name(), c)
	}
	c.stopOnce.Do(func() { close(c.stopCh) })
	c.SetRunning(false)
	return nil
}

// Send delivers an outbound message to a Zalo chat.
func (c *Channel) Send(_ context.Context, msg bus.OutboundMessage) error {
	if !c.IsRunning() {
		return fmt.Errorf("zalo bot not running")
	}

	// Strip markdown — Zalo does not support any markup rendering.
	msg.Content = StripMarkdown(msg.Content)

	// Check for media in content (URL-based photo sending)
	if strings.Contains(msg.Content, "[photo:") {
		// Extract photo URL from "[photo:URL]" pattern
		if start := strings.Index(msg.Content, "[photo:"); start >= 0 {
			end := strings.Index(msg.Content[start:], "]")
			if end > 0 {
				photoURL := msg.Content[start+7 : start+end]
				caption := strings.TrimSpace(msg.Content[:start] + msg.Content[start+end+1:])
				return c.sendPhoto(msg.ChatID, photoURL, caption)
			}
		}
	}

	// Send as text, chunking if over 2000 chars
	return c.sendChunkedText(msg.ChatID, msg.Content)
}

// --- Polling ---

func (c *Channel) pollLoop(ctx context.Context) {
	slog.Info("zalo polling loop started")

	for {
		select {
		case <-ctx.Done():
			slog.Info("zalo polling loop stopped (context)")
			return
		case <-c.stopCh:
			slog.Info("zalo polling loop stopped")
			return
		default:
		}

		updates, err := c.getUpdates(defaultPollTimeout)
		if err != nil {
			// 408 = no updates (timeout), not an error
			if !strings.Contains(err.Error(), "408") {
				slog.Warn("zalo getUpdates error", "error", err)
				select {
				case <-ctx.Done():
					return
				case <-c.stopCh:
					return
				case <-time.After(pollErrorBackoff):
				}
			}
			continue
		}

		for _, update := range updates {
			c.processUpdate(update)
		}
	}
}

func (c *Channel) processUpdate(update zaloUpdate) {
	switch update.EventName {
	case "message.text.received":
		if update.Message != nil {
			c.handleTextMessage(update.Message)
		}
	case "message.image.received":
		if update.Message != nil {
			c.handleImageMessage(update.Message)
		}
	default:
		slog.Debug("zalo unsupported event", "event", update.EventName)
	}
}

func (c *Channel) handleTextMessage(msg *zaloMessage) {
	ctx := context.Background()
	ctx = store.WithTenantID(ctx, c.TenantID())
	senderID := msg.From.ID
	if senderID == "" {
		slog.Warn("zalo: dropping text message with empty sender ID", "message_id", msg.MessageID)
		return
	}
	chatID := msg.Chat.ID
	if chatID == "" {
		chatID = senderID
	}

	isGroup := isGroupChat(msg)
	if !c.checkPolicy(ctx, msg, senderID, chatID, isGroup) {
		return
	}

	content := msg.Text
	if content == "" {
		content = "[empty message]"
	}

	slog.Debug("zalo text message received",
		"sender_id", senderID,
		"chat_id", chatID,
		"preview", channels.Truncate(content, 50),
	)

	metadata := map[string]string{
		"message_id": msg.MessageID,
		"platform":   "zalo",
	}
	if msg.From.Username != "" {
		// Read by the gateway consumer to fill channel_contacts.display_name.
		metadata["display_name"] = msg.From.Username
	}

	content, peerKind := annotateForGroup(msg, chatID, content, metadata, isGroup)
	c.HandleAuthorizedMessage(senderID, chatID, content, nil, metadata, peerKind)
}

func (c *Channel) handleImageMessage(msg *zaloMessage) {
	ctx := context.Background()
	ctx = store.WithTenantID(ctx, c.TenantID())
	senderID := msg.From.ID
	if senderID == "" {
		slog.Warn("zalo: dropping image message with empty sender ID", "message_id", msg.MessageID)
		return
	}
	chatID := msg.Chat.ID
	if chatID == "" {
		chatID = senderID
	}

	isGroup := isGroupChat(msg)
	if !c.checkPolicy(ctx, msg, senderID, chatID, isGroup) {
		return
	}

	content := msg.Caption
	if content == "" {
		content = "[image]"
	}

	// Download photo from Zalo CDN to local temp file (CDN URLs are auth-restricted/expiring)
	var media []string
	var photoURL string
	switch {
	case msg.PhotoURL != "":
		photoURL = msg.PhotoURL
	case msg.Photo != "":
		photoURL = msg.Photo
	}

	if photoURL != "" {
		localPath, err := c.downloadMedia(photoURL)
		if err != nil {
			slog.Warn("zalo photo download failed, passing URL as fallback",
				"photo_url", photoURL, "error", err)
			media = []string{photoURL}
		} else {
			media = []string{localPath}
		}
	}

	slog.Info("zalo image message received",
		"sender_id", senderID,
		"chat_id", chatID,
		"photo_url", photoURL,
		"has_media", len(media) > 0,
	)

	metadata := map[string]string{
		"message_id": msg.MessageID,
		"platform":   "zalo",
	}
	if msg.From.Username != "" {
		// Read by the gateway consumer to fill channel_contacts.display_name.
		metadata["display_name"] = msg.From.Username
	}

	content, peerKind := annotateForGroup(msg, chatID, content, metadata, isGroup)
	c.HandleAuthorizedMessage(senderID, chatID, content, media, metadata, peerKind)
}

// --- Policy ---

// isGroupChat reports whether msg was sent in a group. Zalo sets chat_type
// to "GROUP" or "PRIVATE" (seen in a real group payload, #1543). When
// chat_type is missing, fall back to the IDs: in a 1-1 chat chat.id is the
// sender's user ID, in a group it is the group ID ("zgr-...").
func isGroupChat(msg *zaloMessage) bool {
	switch strings.ToUpper(msg.Chat.Type) {
	case "GROUP":
		return true
	case "PRIVATE":
		return false
	}
	return msg.Chat.ID != "" && msg.Chat.ID != msg.From.ID
}

// checkPolicy applies the group policy to group messages and the DM policy
// to the rest.
func (c *Channel) checkPolicy(ctx context.Context, msg *zaloMessage, senderID, chatID string, isGroup bool) bool {
	if isGroup {
		return c.checkGroupPolicy(ctx, senderID, chatID, msg.From.Username)
	}
	return c.checkDMPolicy(ctx, senderID, chatID, msg.From.Username)
}

// checkGroupPolicy enforces group_policy. Under "pairing" the group itself
// is paired (sender "group:<id>"), so one approval covers every member.
// senderName is stored as requested_by: Zalo gives no group name, so the
// member who asked is the only way to tell groups apart on the Nodes page.
func (c *Channel) checkGroupPolicy(ctx context.Context, senderID, groupID, senderName string) bool {
	// allow_from may list group IDs next to user IDs: a listed group is
	// allowed for every member under the allowlist policy.
	if c.groupPolicy == "allowlist" && c.HasAllowList() && c.IsAllowed(groupID) {
		return true
	}
	switch c.CheckGroupPolicy(ctx, senderID, groupID, c.groupPolicy) {
	case channels.PolicyAllow:
		return true
	case channels.PolicyNeedsPairing:
		var meta map[string]string
		if name := channels.SanitizeDisplayName(senderName); name != "" {
			meta = map[string]string{"requested_by": name}
		}
		c.sendPairingReply(ctx, "group:"+groupID, groupID, meta)
		return false
	default:
		slog.Debug("zalo group message rejected by policy", "group_id", groupID, "policy", c.groupPolicy)
		return false
	}
}

// annotateForGroup prefixes a group message with "[From: name]" so the model
// can tell members apart, and marks it as a group message. DMs pass through.
func annotateForGroup(msg *zaloMessage, chatID, content string, metadata map[string]string, isGroup bool) (string, string) {
	if !isGroup {
		return content, "direct"
	}
	name := channels.SanitizeDisplayName(msg.From.Username)
	if name == "" {
		name = msg.From.ID
	}
	metadata["group_id"] = chatID
	return fmt.Sprintf("[From: %s]\n%s", name, content), "group"
}

// --- DM Policy ---

// displayName is the sender's Zalo display name; it is stored with a pairing
// request so the Nodes page can show who is asking.
func (c *Channel) checkDMPolicy(ctx context.Context, senderID, chatID, displayName string) bool {
	result := c.CheckDMPolicy(ctx, senderID, c.dmPolicy)
	switch result {
	case channels.PolicyAllow:
		return true
	case channels.PolicyNeedsPairing:
		var meta map[string]string
		if displayName != "" {
			meta = map[string]string{"display_name": displayName}
		}
		c.sendPairingReply(ctx, senderID, chatID, meta)
		return false
	default:
		slog.Debug("zalo message rejected by policy", "sender_id", senderID, "policy", c.dmPolicy)
		return false
	}
}

// sendPairingReply creates a pairing request and sends the code. meta is
// stored with the request and shown on the Nodes page.
func (c *Channel) sendPairingReply(ctx context.Context, senderID, chatID string, meta map[string]string) {
	ps := c.PairingService()
	if ps == nil {
		return
	}

	if !c.CanSendPairingNotif(senderID, pairingDebounce) {
		return
	}

	code, err := ps.RequestPairing(ctx, senderID, c.Name(), chatID, "default", meta)
	if err != nil {
		slog.Debug("zalo pairing request failed", "sender_id", senderID, "error", err)
		return
	}

	replyText := c.SystemMessage("", systemmessages.KeyPairingAccountRequired, systemmessages.Vars{
		"platform":  "Zalo",
		"sender_id": senderID,
		"code":      code,
	})

	if err := c.sendMessage(chatID, replyText); err != nil {
		slog.Warn("failed to send zalo pairing reply", "error", err)
	} else {
		c.MarkPairingNotifSent(senderID)
		slog.Info("zalo pairing reply sent", "sender_id", senderID, "code", code)
	}
}

// --- Media download ---

const maxMediaBytes = 10 * 1024 * 1024 // 10MB

// downloadMedia fetches a photo from a Zalo CDN URL and saves it as a local temp file.
// Zalo CDN URLs are auth-restricted and expire, so we must download immediately.
func (c *Channel) downloadMedia(url string) (string, error) {
	resp, err := c.client.Get(url)
	if err != nil {
		return "", fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("http %d", resp.StatusCode)
	}

	// Detect extension from Content-Type
	ext := ".jpg"
	ct := resp.Header.Get("Content-Type")
	switch {
	case strings.Contains(ct, "png"):
		ext = ".png"
	case strings.Contains(ct, "gif"):
		ext = ".gif"
	case strings.Contains(ct, "webp"):
		ext = ".webp"
	}

	f, err := os.CreateTemp("", "goclaw_zalo_*"+ext)
	if err != nil {
		return "", fmt.Errorf("create temp: %w", err)
	}
	defer f.Close()

	n, err := io.Copy(f, io.LimitReader(resp.Body, maxMediaBytes))
	if err != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("write: %w", err)
	}
	if n == 0 {
		os.Remove(f.Name())
		return "", fmt.Errorf("empty response")
	}

	slog.Debug("zalo media downloaded", "path", f.Name(), "size", n)
	return f.Name(), nil
}

// --- Chunked text sending ---

func (c *Channel) sendChunkedText(chatID, text string) error {
	for _, chunk := range channels.ChunkMarkdown(text, maxTextLength) {
		if err := c.sendMessage(chatID, chunk); err != nil {
			return err
		}
	}
	return nil
}

// --- API methods ---

type zaloAPIResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result,omitempty"`
	ErrorCode   int             `json:"error_code,omitempty"`
	Description string          `json:"description,omitempty"`
}

type zaloBotInfo struct {
	ID   string `json:"id"`
	Name string `json:"display_name"`
}

type zaloMessage struct {
	MessageID string   `json:"message_id"`
	Text      string   `json:"text"`
	Photo     string   `json:"photo"`
	PhotoURL  string   `json:"photo_url"`
	Caption   string   `json:"caption"`
	From      zaloFrom `json:"from"`
	Chat      zaloChat `json:"chat"`
	Date      int64    `json:"date"`
}

type zaloFrom struct {
	ID       string `json:"id"`
	Username string `json:"display_name"`
}

type zaloChat struct {
	ID   string `json:"id"`
	Type string `json:"chat_type"`
}

type zaloUpdate struct {
	EventName string       `json:"event_name"`
	Message   *zaloMessage `json:"message,omitempty"`
}

type zaloWebhookVerification struct {
	OK         bool   `json:"ok"`
	Outcome    string `json:"outcome,omitempty"`
	Hint       string `json:"hint,omitempty"`
	StatusCode int    `json:"status_code,omitempty"`
	Message    string `json:"message,omitempty"`
}

func (v *zaloWebhookVerification) detail() string {
	if v == nil {
		return ""
	}
	var parts []string
	if v.Outcome != "" {
		parts = append(parts, v.Outcome)
	}
	if v.StatusCode != 0 {
		parts = append(parts, fmt.Sprintf("status=%d", v.StatusCode))
	}
	if v.Hint != "" {
		parts = append(parts, v.Hint)
	}
	if v.Message != "" {
		parts = append(parts, v.Message)
	}
	return strings.Join(parts, ": ")
}

type zaloSetWebhookResult struct {
	URL          string                   `json:"url,omitempty"`
	UpdatedAt    int64                    `json:"updated_at,omitempty"`
	Verification *zaloWebhookVerification `json:"verification,omitempty"`
}

func (c *Channel) callAPI(method string, body any) (json.RawMessage, error) {
	return c.callAPIWith(context.Background(), c.client, method, body)
}

func (c *Channel) callAPIWith(ctx context.Context, client *http.Client, method string, body any) (json.RawMessage, error) {
	url := fmt.Sprintf("%s/bot%s/%s", apiBase, c.token, method)

	var reqBody io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request: %w", err)
		}
		reqBody = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", url, reqBody)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("api call %s: %w", method, err)
	}
	defer resp.Body.Close()

	respData, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	var apiResp zaloAPIResponse
	if err := json.Unmarshal(respData, &apiResp); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}

	if !apiResp.OK {
		return nil, fmt.Errorf("zalo API error %d: %s", apiResp.ErrorCode, apiResp.Description)
	}

	return apiResp.Result, nil
}

func (c *Channel) getMe() (*zaloBotInfo, error) {
	result, err := c.callAPI("getMe", nil)
	if err != nil {
		return nil, err
	}

	var info zaloBotInfo
	if err := json.Unmarshal(result, &info); err != nil {
		return nil, fmt.Errorf("unmarshal bot info: %w", err)
	}
	return &info, nil
}

func (c *Channel) getUpdates(timeout int) ([]zaloUpdate, error) {
	params := map[string]any{
		"timeout": timeout,
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second+pollTimeoutHeadroom)
	defer cancel()

	result, err := c.callAPIWith(ctx, c.pollClient, "getUpdates", params)
	if err != nil {
		return nil, err
	}

	var update zaloUpdate
	if err := json.Unmarshal(result, &update); err != nil {
		return nil, fmt.Errorf("unmarshal updates: %w", err)
	}
	if update.EventName == "" {
		return nil, nil
	}
	return []zaloUpdate{update}, nil
}

func (c *Channel) setWebhook(url, secretToken string) (*zaloSetWebhookResult, error) {
	params := map[string]any{
		"url":          url,
		"secret_token": secretToken,
	}
	result, err := c.callAPI("setWebhook", params)
	if err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, nil
	}
	var res zaloSetWebhookResult
	if err := json.Unmarshal(result, &res); err != nil {
		return nil, fmt.Errorf("unmarshal setWebhook result: %w", err)
	}
	return &res, nil
}

func (c *Channel) deleteWebhook() error {
	_, err := c.callAPI("deleteWebhook", nil)
	return err
}

func (c *Channel) sendMessage(chatID, text string) error {
	params := map[string]any{
		"chat_id": chatID,
		"text":    text,
	}

	_, err := c.callAPI("sendMessage", params)
	return err
}

func (c *Channel) sendPhoto(chatID, photoURL, caption string) error {
	params := map[string]any{
		"chat_id": chatID,
		"photo":   photoURL,
	}
	if caption != "" {
		params["caption"] = caption
	}

	_, err := c.callAPI("sendPhoto", params)
	return err
}
