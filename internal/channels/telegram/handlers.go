package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"

	"github.com/nextlevelbuilder/goclaw/internal/audio"
	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/channels/typing"
	"github.com/nextlevelbuilder/goclaw/internal/store"
	"github.com/nextlevelbuilder/goclaw/internal/tools"
)

// handleMessage processes an incoming Telegram update.
func (c *Channel) handleMessage(ctx context.Context, update telego.Update) {
	// Inject tenant scope so store queries filter by the correct tenant_id.
	ctx = store.WithTenantID(ctx, c.TenantID())

	// Channel posts arrive as update.ChannelPost (same *telego.Message type) and
	// are routed through the same group-style gate below.
	message := update.Message
	if message == nil {
		message = update.ChannelPost
	}
	if message == nil {
		return
	}
	user, isChannel := resolveMessageSender(message)

	// Proactive migration detection: group upgraded to supergroup.
	// Must run BEFORE isServiceMessage() — migration messages have no text/media.
	if message.MigrateToChatID != 0 {
		slog.Info("telegram: group migrated to supergroup (inbound)",
			"old_chat_id", message.Chat.ID, "new_chat_id", message.MigrateToChatID)
		c.migrateGroupChat(ctx, message.Chat.ID, message.MigrateToChatID)
		return
	}

	// Learn forum topics (name → thread id) so the agent can later post to a
	// topic by name. forum_topic_created is a service message (no content), so
	// capture it BEFORE the isServiceMessage skip below.
	if message.ForumTopicCreated != nil && message.MessageThreadID != 0 {
		if cc := c.ContactCollector(); cc != nil {
			topicCtx := store.WithTenantID(ctx, c.TenantID())
			cc.EnsureContact(topicCtx, c.Type(), c.Name(),
				fmt.Sprintf("%d", message.Chat.ID), "",
				message.ForumTopicCreated.Name, "",
				"group", "topic",
				fmt.Sprintf("%d", message.MessageThreadID), "topic")
		}
		slog.Info("telegram: forum topic learned",
			"chat_id", message.Chat.ID, "thread_id", message.MessageThreadID,
			"name", message.ForumTopicCreated.Name)
		return
	}

	// Skip service messages (member added/removed, title changed, etc.).
	// These have no text/caption and no meaningful media — processing them
	// pollutes mention gate and history with "[empty message]" entries.
	if isServiceMessage(message) {
		slog.Debug("telegram service message skipped",
			"chat_id", message.Chat.ID,
			"new_members", len(message.NewChatMembers),
			"left_member", message.LeftChatMember != nil,
		)
		return
	}

	if user == nil {
		// Non-channel message with no sender (e.g. some service posts): drop.
		return
	}

	userID := fmt.Sprintf("%d", user.ID)
	senderID := userID

	// Channels reuse the group path (mention/trigger gate, pairing, history).
	isGroup := message.Chat.Type == "group" || message.Chat.Type == "supergroup" || isChannel

	slog.Debug("telegram message received",
		"chat_type", message.Chat.Type,
		"chat_id", message.Chat.ID,
		"is_group", isGroup,
		"user_id", user.ID,
		"username", user.Username,
		"channel", c.Name(),
		"text_preview", channels.Truncate(message.Text, 60),
	)

	// Forum detection (matching TS: resolveTelegramForumThreadId in src/telegram/bot/helpers.ts).
	// For non-forum groups: ignore message_thread_id (it's reply context, not a topic).
	// For forum groups without message_thread_id: default to General topic (ID=1).
	isForum := isGroup && message.Chat.IsForum
	messageThreadID := 0
	if isForum {
		messageThreadID = message.MessageThreadID
		if messageThreadID == 0 {
			messageThreadID = telegramGeneralTopicID
		}
	}

	// DM thread detection: preserve message_thread_id in private chats for session isolation.
	// Telegram supports topics/threads in bot DMs.
	dmThreadID := 0
	if !isGroup && message.MessageThreadID > 0 {
		dmThreadID = message.MessageThreadID
	}

	chatID := message.Chat.ID
	chatIDStr := fmt.Sprintf("%d", chatID)

	// Resolve per-topic config (matching TS resolveTelegramGroupConfig).
	// Merges: global defaults → wildcard group ("*") → specific group → specific topic.
	var topicCfg resolvedTopicConfig
	if isGroup {
		topicCfg = resolveTopicConfig(c.config, chatIDStr, messageThreadID)
	}

	// Group policy + enabled check (matching TS: groupPolicy ?? "open").
	if isGroup {
		// Per-topic enabled gate: if explicitly disabled, reject.
		if !topicCfg.isEnabled() {
			slog.Debug("telegram group message rejected: topic disabled",
				"chat_id", chatID, "topic_id", messageThreadID)
			return
		}

		groupPolicy := topicCfg.groupPolicy
		if groupPolicy == "" {
			groupPolicy = "open"
		}

		switch groupPolicy {
		case "disabled":
			slog.Debug("telegram group message rejected: groups disabled", "chat_id", message.Chat.ID)
			return
		case "allowlist":
			allowed := false
			for _, a := range topicCfg.allowFrom {
				if a == userID || a == senderID {
					allowed = true
					break
				}
			}
			if !allowed {
				slog.Debug("telegram group message rejected by allowlist",
					"user_id", userID, "username", user.Username, "chat_id", chatID,
				)
				return
			}
		default: // "open"
		}
	}

	// DM access control (matching TS: default is "pairing").
	if !isGroup {
		dmPolicy := c.config.DMPolicy
		if dmPolicy == "" {
			dmPolicy = "pairing"
		}

		switch dmPolicy {
		case "disabled":
			slog.Debug("telegram message rejected: DMs disabled", "user_id", userID)
			return

		case "open":
			// Allow all senders.

		case "allowlist":
			if !c.IsAllowed(userID) && !c.IsAllowed(senderID) {
				slog.Debug("telegram message rejected by allowlist",
					"user_id", userID, "username", user.Username,
				)
				return
			}

		default: // "pairing" or unknown → secure default
			paired := false
			if ps := c.PairingService(); ps != nil {
				p1, err1 := ps.IsPaired(ctx, userID, c.Name())
				p2, err2 := ps.IsPaired(ctx, senderID, c.Name())
				if err1 != nil || err2 != nil {
					slog.Warn("security.pairing_check_failed, denying access (fail-closed)",
						"user_id", userID, "channel", c.Name(), "err1", err1, "err2", err2)
				} else {
					paired = p1 || p2
				}
			}
			inAllowList := c.HasAllowList() && (c.IsAllowed(userID) || c.IsAllowed(senderID))

			if !paired && !inAllowList {
				slog.Debug("telegram message rejected: sender not paired",
					"user_id", userID, "username", user.Username, "dm_policy", dmPolicy,
				)
				c.sendPairingReply(ctx, message.Chat.ID, userID, user.Username, strings.TrimSpace(user.FirstName+" "+user.LastName))
				return
			}
		}
	}

	// Build composite localKey for sync.Map operations.
	// Forum topics get separate state (placeholders, streams, reactions, history).
	// TS ref: buildTelegramGroupPeerId() in src/telegram/bot/helpers.ts.
	localKey := chatIDStr
	if isForum && messageThreadID > 0 {
		localKey = fmt.Sprintf("%s:topic:%d", chatIDStr, messageThreadID)
	} else if dmThreadID > 0 {
		localKey = fmt.Sprintf("%s:thread:%d", chatIDStr, dmThreadID)
	}

	// Store thread ID for streaming/send use (looked up by localKey later).
	if messageThreadID > 0 {
		c.threadIDs.Store(localKey, messageThreadID)
	} else if dmThreadID > 0 {
		c.threadIDs.Store(localKey, dmThreadID)
	}

	// Extract text content
	content := ""
	if message.Text != "" {
		content += message.Text
	}
	if message.Caption != "" {
		if content != "" {
			content += "\n"
		}
		content += message.Caption
	}

	// Build lightweight media tags from message metadata (no download).
	// Used for pending history recording and bot command handling.
	// Actual media download + processing is deferred until after mention gating.
	if tags := lightweightMediaTags(message); tags != "" {
		if content != "" {
			content = tags + "\n\n" + content
		} else {
			content = tags
		}
	}

	// Handle bot commands BEFORE enriching with reply/forward context.
	// Command parsing (SplitN on spaces) breaks when reply context is appended with newlines,
	// e.g. "/addwriter@bot\n\n[Replying to ...]" — the bot-username check fails.
	if handled := c.handleBotCommand(ctx, message, chatID, chatIDStr, localKey, content, senderID, isGroup, isForum, messageThreadID); handled {
		return
	}

	// Enrich content with forward/reply/location context
	msgCtx := buildMessageContext(message, c.bot.Username())
	content = enrichContentWithContext(content, msgCtx)

	if content == "" {
		content = "[empty message]"
	}

	// Compute sender label for group context (used in history + current message annotation)
	displayName := strings.TrimSpace(user.FirstName + " " + user.LastName)
	senderLabel := displayName
	if user.Username != "" {
		if displayName != "" {
			senderLabel = "@" + user.Username + " (" + displayName + ")"
		} else {
			senderLabel = "@" + user.Username
		}
	}

	// --- Group mention gating (matching TS mentionGate logic) ---
	// Also check implicit mention via reply-to-bot
	//
	// mention_mode controls multi-bot behavior in groups:
	//   "strict" (default): only respond when explicitly @mentioned (require_mention=true)
	//   "yield": respond to all messages UNLESS another bot/user is @mentioned (and not us)
	//            — enables "shared group" where all bots listen, but yield when someone is called by name
	mentionMode := topicCfg.effectiveMentionMode(c.mentionMode)
	if isGroup && (topicCfg.effectiveRequireMention(c.RequireMention()) || mentionMode == "yield") {
		botUsername := c.bot.Username()

		// In yield mode, skip messages from other bots to prevent infinite loops.
		// Bot A responds → Bot B sees it as "no specific mention" → responds → loop.
		// Only skip when our bot is NOT explicitly mentioned — allow cross-bot @commands.
		if mentionMode == "yield" && user.IsBot && user.Username != botUsername && !c.detectMention(message, botUsername) {
			// Respect pairing guard — don't record history in unpaired groups.
			if topicCfg.groupPolicy == "pairing" && c.PairingService() != nil {
				if !c.IsGroupApproved(chatIDStr) {
					groupSenderID := fmt.Sprintf("group:%d", chatID)
					paired, pairErr := c.PairingService().IsPaired(ctx, groupSenderID, c.Name())
					if pairErr != nil {
						slog.Warn("security.pairing_check_failed, denying access (fail-closed)",
							"group_sender", groupSenderID, "channel", c.Name(), "error", pairErr)
					}
					if paired {
						c.MarkGroupApproved(chatIDStr)
					} else {
						return
					}
				}
			}
			c.GroupHistory().Record(localKey, channels.HistoryEntry{
				Sender:    senderLabel,
				SenderID:  senderID,
				Body:      content,
				MediaRefs: extractMediaRefs(message),
				Timestamp: time.Unix(int64(message.Date), 0),
				MessageID: fmt.Sprintf("%d", message.MessageID),
			}, c.HistoryLimit())
			return
		}

		wasMentioned := c.detectMention(message, botUsername)

		// Reply to bot's message counts as implicit mention
		if !wasMentioned && msgCtx.ReplyInfo != nil && msgCtx.ReplyInfo.IsBotReply {
			wasMentioned = true
		}

		// Trigger words: naming the bot by one of its agent's IDENTITY.md aliases
		// (e.g. "Alice") wakes it in groups without an explicit @mention.
		if !wasMentioned && c.matchesTriggerWords(ctx, message) {
			wasMentioned = true
		}

		// Yield mode: skip only if another bot/user is explicitly mentioned (not us).
		// If nobody is mentioned → respond. If we are mentioned → respond.
		if mentionMode == "yield" && !wasMentioned {
			// In yield mode, respond unless someone else was specifically called out
			if !c.hasOtherMention(message, botUsername) {
				wasMentioned = true // treat as mentioned — no specific target, all bots respond
			}
		}

		slog.Debug("telegram group mention gate",
			"chat_id", chatID,
			"bot_username", botUsername,
			"require_mention", c.RequireMention(),
			"mention_mode", mentionMode,
			"was_mentioned", wasMentioned,
			"text_preview", channels.Truncate(content, 60),
		)

		if !wasMentioned {
			// Guard: skip recording for unpaired groups — don't leak message data.
			// Uses approvedGroups cache (same pattern as the pairing gate below).
			if topicCfg.groupPolicy == "pairing" && c.PairingService() != nil {
				if !c.IsGroupApproved(chatIDStr) {
					groupSenderID := fmt.Sprintf("group:%d", chatID)
					paired, pairErr := c.PairingService().IsPaired(ctx, groupSenderID, c.Name())
					if pairErr != nil {
						slog.Warn("security.pairing_check_failed, denying access (fail-closed)",
							"group_sender", groupSenderID, "channel", c.Name(), "error", pairErr)
					}
					if paired {
						c.MarkGroupApproved(chatIDStr)
					} else {
						return // silently skip — no pending history, no contact
					}
				}
			}

			c.GroupHistory().Record(localKey, channels.HistoryEntry{
				Sender:    senderLabel,
				SenderID:  senderID,
				Body:      content,
				MediaRefs: extractMediaRefs(message),
				Timestamp: time.Unix(int64(message.Date), 0),
				MessageID: fmt.Sprintf("%d", message.MessageID),
			}, c.HistoryLimit())

			// Collect contact even when bot is not mentioned (cache prevents DB spam).
			if cc := c.ContactCollector(); cc != nil {
				contactName := strings.TrimSpace(user.FirstName + " " + user.LastName)
				cc.EnsureContact(ctx, c.Type(), c.Name(), senderID, userID, contactName, user.Username, "group", "user", "", "")
				// Also collect group chat itself as a contact (for group permission / merge).
				cc.EnsureContact(ctx, c.Type(), c.Name(), chatIDStr, "", message.Chat.Title, "", "group", "group", "", "")
				// Collect forum topic as a distinct delivery target (including General).
				if isForum && messageThreadID > 0 {
					threadStr := fmt.Sprintf("%d", messageThreadID)
					// Empty display_name: don't overwrite the real topic name learned
					// from forum_topic_created with the group title (COALESCE keeps it).
					cc.EnsureContact(ctx, c.Type(), c.Name(), chatIDStr, "", "", "", "group", "topic", threadStr, "topic")
				}
			}

			slog.Debug("telegram group message recorded (no mention)",
				"chat_id", chatID, "sender", senderLabel,
			)
			return
		}
	}

	// Strip bot's own @mention so the LLM sees clean content and does not
	// mistake itself for another bot (cross-channel parity with Slack/Feishu).
	// Re-check empty state: a message containing only "@botname" becomes empty
	// after stripping, so we restore the placeholder used for originally-empty inbounds.
	content = stripBotMention(content, c.bot.Username())
	if content == "" {
		content = "[empty message]"
	}

	// --- Group pairing gate (only reached when bot is mentioned) ---
	if isGroup && topicCfg.groupPolicy == "pairing" && c.PairingService() != nil {
		if !c.IsGroupApproved(chatIDStr) {
			groupSenderID := fmt.Sprintf("group:%d", chatID)
			paired, err := c.PairingService().IsPaired(ctx, groupSenderID, c.Name())
			if err != nil {
				slog.Warn("security.pairing_check_failed, denying access (fail-closed)",
					"group_sender", groupSenderID, "channel", c.Name(), "error", err)
			}
			if paired {
				c.MarkGroupApproved(chatIDStr)
			} else {
				c.sendGroupPairingReply(ctx, chatID, chatIDStr, groupSenderID, localKey, messageThreadID, message.Chat.Title)
				return
			}
		}
	}

	// All gates passed — hand off to processResolvedMessage for media resolution
	// and downstream dispatch. members=[message] for single-message path; the
	// album branch below coalesces Telegram media-group members so downstream
	// sees ONE synthesized message per album (fixes #63).
	rctx := resolvedMessageContext{
		content:         content,
		userID:          userID,
		senderID:        senderID,
		senderLabel:     senderLabel,
		chatID:          chatID,
		chatIDStr:       chatIDStr,
		localKey:        localKey,
		isGroup:         isGroup,
		isForum:         isForum,
		messageThreadID: messageThreadID,
		dmThreadID:      dmThreadID,
		topicCfg:        topicCfg,
	}

	// Album coalescing: if this update carries a MediaGroupID, push to the
	// aggregator and return — the silence-window flush dispatches ONE call
	// with all members. Push returns false on empty MediaGroupID (this branch
	// won't be entered), aggregator stopped (post-shutdown), sender-rebind
	// security drop, per-buffer overflow, or global overflow. In those cases
	// fall through to single-message dispatch so the message is never silently
	// lost.
	if message.MediaGroupID != "" && c.albumAgg != nil {
		if c.albumAgg.Push(message, rctx) {
			return
		}
	}
	c.processResolvedMessage(ctx, rctx, []*telego.Message{message})
}

// processResolvedMessage handles the post-gate phase of an inbound: media
// resolution → content enrichment → typing → metadata → PublishInbound. It is
// the shared entry point for single-message dispatch (members = []{rep}) and
// album-flush dispatch (members = N buffered album members; rep = members[0]).
//
// Album behavior: media is resolved for every member, concatenated in arrival
// order; reply context / forward context / caption come from members[0] only
// (Telegram puts these on the first album message).
func (c *Channel) processResolvedMessage(ctx context.Context, rctx resolvedMessageContext, members []*telego.Message) {
	if len(members) == 0 {
		return
	}
	rep := members[0]
	// Channel posts have no From — synthesize a sender from the channel (same as
	// handleMessage) so the user.* metadata below never nil-derefs.
	user, _ := resolveMessageSender(rep)
	if user == nil {
		return
	}
	content := rctx.content

	// --- Media download (only when bot will process the message) ---
	// Deferred until after mention + pairing gates to avoid downloading
	// media for messages that only get recorded in pending history.
	var mediaList []MediaInfo
	var mediaErrors []MediaError
	for _, m := range members {
		ml, me := c.resolveMedia(ctx, m)
		mediaList = append(mediaList, ml...)
		mediaErrors = append(mediaErrors, me...)
	}
	if rep.ReplyToMessage != nil {
		replyMedia, replyErrors := c.resolveMedia(ctx, rep.ReplyToMessage)
		if len(replyMedia) > 0 {
			// Tag reply media so LLM knows which images came from the replied-to message.
			for i := range replyMedia {
				replyMedia[i].FromReply = true
			}
			// Reply media first (context), current media second.
			mediaList = append(replyMedia, mediaList...)
			slog.Debug("telegram: resolved media from replied message",
				"reply_msg_id", rep.ReplyToMessage.MessageID,
				"media_count", len(replyMedia),
			)
		}
		mediaErrors = append(mediaErrors, replyErrors...)
	}

	var mediaFiles []bus.MediaFile
	if len(mediaList) > 0 {
		var extraContent strings.Builder
		for i := range mediaList {
			m := &mediaList[i]
			switch m.Type {
			case "audio", "voice":
				transcript, sttErr := c.transcribeMediaAudio(ctx, *m)
				if sttErr != nil {
					slog.Warn("telegram: STT transcription failed",
						"type", m.Type,
						"mime", telegramAudioSTTMime(m.ContentType),
						"error", sttErr)
				} else if transcript != "" {
					m.Transcript = transcript
				}
			case "document":
				if m.FileName != "" && m.FilePath != "" {
					docContent, err := extractDocumentContent(m.FilePath, m.FileName)
					if err != nil {
						slog.Warn("document extraction failed", "file", m.FileName, "error", err)
					} else if docContent != "" {
						extraContent.WriteString("\n\n" + docContent)
					}
				}
			case "video", "animation":
				// Handled by read_video tool via MediaRef pipeline.
			}
			if m.FilePath != "" {
				mediaFiles = append(mediaFiles, bus.MediaFile{
					Path:     m.FilePath,
					MimeType: m.ContentType,
					Filename: m.FileName,
				})
			}
		}

		// Replace lightweight media tags with full tags (includes transcripts).
		fullTags := buildMediaTags(mediaList)
		lightTags := lightweightMediaTags(rep)
		if lightTags != "" && fullTags != "" {
			content = strings.Replace(content, lightTags, fullTags, 1)
		} else if fullTags != "" {
			if content != "" {
				content = fullTags + "\n\n" + content
			} else {
				content = fullTags
			}
		}
		if extraContent.String() != "" {
			content += extraContent.String()
		}
	}

	// Annotate content + notify user for any media download failures.
	// Replace the per-type lightweight tag with an error-annotated version so the
	// model knows the specific media was skipped and why.
	if len(mediaErrors) > 0 {
		for _, me := range mediaErrors {
			errTag := fmt.Sprintf("[sent media (%s) — skipped: %s]", me.Type, me.Reason)
			if lightTag := lightweightTagForType(me.Type, rep); lightTag != "" {
				content = strings.Replace(content, lightTag, errTag, 1)
			} else {
				content = errTag + "\n" + content
			}
		}

		// Send a short reply so the user knows their file was skipped.
		for _, me := range mediaErrors {
			var errText string
			if me.MaxBytes > 0 {
				errText = fmt.Sprintf("⚠️ File too large (max %d MB). Skipped.", me.MaxBytes/(1024*1024))
			} else {
				errText = "⚠️ Failed to download the attached file. Skipped."
			}
			_ = c.sendHTML(ctx, rctx.chatID, errText, 0, rctx.messageThreadID)
		}
	}

	slog.Debug("telegram message received",
		"sender_id", rctx.senderID,
		"chat_id", rctx.chatIDStr,
		"preview", channels.Truncate(content, 50),
	)

	// Build context from pending group history (if any).
	// Annotate current message with sender name so LLM knows who is talking.
	finalContent := content
	if rctx.isGroup {
		annotated := fmt.Sprintf("[From: %s]\n%s", rctx.senderLabel, content)
		if c.HistoryLimit() > 0 {
			// Resolve deferred media from history entries (lazy download).
			if histRefs := c.GroupHistory().CollectMediaRefs(rctx.localKey); len(histRefs) > 0 {
				histMedia, histErrors := c.resolveMediaRefs(ctx, histRefs)
				if len(histMedia) > 0 {
					mediaFiles = prependMediaInfoFiles(mediaFiles, histMedia)
					histTags := buildMediaTags(histMedia)
					annotated = "[Media from recent group messages — only analyze if user asks about them]\n" + histTags + "\n[/Media]\n\n" + annotated
				}
				for _, e := range histErrors {
					slog.Warn("telegram: history media download failed",
						"type", e.Type, "reason", e.Reason)
				}
			}
			finalContent = c.GroupHistory().BuildContext(rctx.localKey, annotated, c.HistoryLimit())
		} else {
			finalContent = annotated
		}
	} else {
		// DM: annotate with sender identity so the agent knows who is messaging.
		finalContent = fmt.Sprintf("[From: %s]\n%s", rctx.senderLabel, content)
	}

	// Send typing indicator with keepalive + TTL safety net.
	// Telegram typing expires after 5s, so keepalive every 4s.
	// TTL auto-stops after 60s to prevent stuck indicators.
	chatIDObj := tu.ID(rctx.chatID)
	typingCtrl := typing.New(typing.Options{
		MaxDuration:       60 * time.Second,
		KeepaliveInterval: 4 * time.Second,
		StartFn: func() error {
			action := tu.ChatAction(chatIDObj, telego.ChatActionTyping)
			if rctx.messageThreadID > 0 {
				action.MessageThreadID = rctx.messageThreadID
			}
			return c.bot.SendChatAction(ctx, action)
		},
	})
	// Stop previous typing controller for this chat/topic (if any)
	if prev, ok := c.typingCtrls.Load(rctx.localKey); ok {
		prev.(*typing.Controller).Stop()
	}
	c.typingCtrls.Store(rctx.localKey, typingCtrl)
	typingCtrl.Start()

	// Stop previous thinking animation for this chat/topic
	if prevStop, ok := c.stopThinking.Load(rctx.localKey); ok {
		if cf, ok := prevStop.(*thinkingCancel); ok {
			cf.Cancel()
		}
	}

	// Create thinking cancel for this chat/topic
	_, thinkCancel := context.WithCancel(ctx)
	c.stopThinking.Store(rctx.localKey, &thinkingCancel{fn: thinkCancel})

	// No "Thinking..." placeholder — the DraftStream creates its own message
	// on the first streaming chunk (sendMessage on first flush).
	// This avoids "reply to deleted message" artifacts and is cleaner UX:
	// user sees typing indicator → first content appears directly.

	metadata := map[string]string{
		"message_id":       fmt.Sprintf("%d", rep.MessageID),
		"user_id":          fmt.Sprintf("%d", user.ID),
		tools.MetaUsername: user.Username,
		"first_name":       user.FirstName,
		"is_group":         fmt.Sprintf("%t", rctx.isGroup),
		"local_key":        rctx.localKey,
	}
	// When this publish coalesces multiple platform messages (album members),
	// seed every sibling MessageID into merged_message_ids so the consumer
	// dedup (cmd/gateway_consumer_dedup.go) blocks Telegram retransmits of
	// non-representative members from triggering a duplicate agent run.
	// Reuses the same key as the bus debouncer's merge path — single sink.
	if len(members) > 1 {
		ids := make([]string, 0, len(members))
		for _, m := range members {
			ids = append(ids, fmt.Sprintf("%d", m.MessageID))
		}
		metadata["merged_message_ids"] = strings.Join(ids, ",")
	}
	if rep.Chat.Title != "" {
		metadata[tools.MetaChatTitle] = rep.Chat.Title
	}
	if rctx.isForum {
		metadata[tools.MetaIsForum] = "true"
		metadata[tools.MetaMessageThreadID] = fmt.Sprintf("%d", rctx.messageThreadID)
	}
	if rctx.dmThreadID > 0 {
		metadata[tools.MetaDMThreadID] = fmt.Sprintf("%d", rctx.dmThreadID)
		metadata[tools.MetaMessageThreadID] = fmt.Sprintf("%d", rctx.dmThreadID)
	}
	// Self-identity hint so the LLM knows its own Telegram handle and does not
	// confuse other bots' @mentions (preserved after stripBotMention) for its own.
	if identity := buildSelfIdentityPrompt(c.bot.Username(), c.botDisplayName); identity != "" {
		metadata[tools.MetaChannelSelfIdentity] = identity
	}

	if rctx.topicCfg.systemPrompt != "" {
		metadata[tools.MetaTopicSystemPrompt] = rctx.topicCfg.systemPrompt
	}
	if rctx.topicCfg.skills != nil {
		metadata[tools.MetaTopicSkills] = strings.Join(rctx.topicCfg.skills, ",")
	}

	peerKind := "direct"
	if rctx.isGroup {
		peerKind = "group"
	}

	// Audio-aware routing: if a voice/audio message was received and a dedicated speaking agent
	// is configured, route to that agent instead of the default channel agent.
	// This prevents voice turns from landing on a text-router agent that cannot handle audio.
	targetAgentID := c.AgentID()
	if c.config.VoiceAgentID != "" {
		for _, m := range mediaList {
			if m.Type == "audio" || m.Type == "voice" {
				targetAgentID = c.config.VoiceAgentID
				slog.Debug("telegram: routing voice inbound to speaking agent",
					"agent_id", targetAgentID, "media_type", m.Type,
				)
				break
			}
		}
	}

	// Per-group/per-topic agent binding: an explicit agent_id on the group or
	// topic config wins over both the voice agent and the channel default,
	// so one bot can serve multiple agents across different groups/topics.
	// resolveBoundAgentID validates the binding lazily (tenant-scoped) and
	// returns "" to fall back to the channel default when the agent is unknown.
	if rctx.isGroup && rctx.topicCfg.agentID != "" {
		if bound := c.resolveBoundAgentID(ctx, rctx.topicCfg.agentID); bound != "" {
			targetAgentID = bound
			slog.Debug("telegram: routing inbound to group/topic-bound agent",
				"agent_id", bound, "chat_id", rctx.chatIDStr, "topic_id", rctx.messageThreadID,
			)
		}
	}

	// Collect contact for processed messages (DM + group-mentioned).
	if cc := c.ContactCollector(); cc != nil {
		contactName := strings.TrimSpace(user.FirstName + " " + user.LastName)
		cc.EnsureContact(ctx, c.Type(), c.Name(), rctx.senderID, rctx.userID, contactName, user.Username, peerKind, "user", "", "")
		// Also collect group chat itself as a contact (for group permission / merge).
		if rctx.isGroup {
			cc.EnsureContact(ctx, c.Type(), c.Name(), rctx.chatIDStr, "", rep.Chat.Title, "", "group", "group", "", "")
			// Collect forum topic as a distinct delivery target (including General).
			if rctx.isForum && rctx.messageThreadID > 0 {
				threadStr := fmt.Sprintf("%d", rctx.messageThreadID)
				cc.EnsureContact(ctx, c.Type(), c.Name(), rctx.chatIDStr, "", "", "", "group", "topic", threadStr, "topic")
			}
		}
	}

	telegramManagerPermissions := c.telegramManagerPermissions()
	c.Bus().PublishInbound(bus.InboundMessage{
		Channel:                    c.Name(),
		SenderID:                   rctx.senderID,
		ChatID:                     rctx.chatIDStr,
		Content:                    finalContent,
		Media:                      mediaFiles,
		PeerKind:                   peerKind,
		UserID:                     rctx.userID,
		AgentID:                    targetAgentID,
		HistoryLimit:               c.HistoryLimit(),
		ToolAllow:                  telegramToolAllowWithManager(rctx.topicCfg.tools, telegramManagerPermissions),
		TelegramManagerPermissions: telegramManagerPermissions,
		TenantID:                   c.TenantID(),
		Metadata:                   metadata,
	})

	// Clear pending history after sending to agent.
	if rctx.isGroup {
		c.GroupHistory().Clear(rctx.localKey)
	}
}

func (c *Channel) telegramManagerPermissions() []string {
	if c.config.TelegramManager == nil || !c.config.TelegramManager.Enabled {
		return nil
	}
	return normalizeTelegramManagerPermissions(c.config.TelegramManager.AllowedActions)
}

func normalizeTelegramManagerPermissions(values []string) []string {
	allowed := map[string]struct{}{
		"chat":         {},
		"member":       {},
		"join_request": {},
		"invite":       {},
		"message":      {},
		"topic":        {},
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		key := strings.ToLower(strings.TrimSpace(value))
		if _, ok := allowed[key]; !ok {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

func telegramToolAllowWithManager(toolAllow []string, permissions []string) []string {
	if len(toolAllow) == 0 || len(permissions) == 0 {
		return toolAllow
	}
	for _, name := range toolAllow {
		if name == "telegram_manager" {
			return toolAllow
		}
	}
	merged := append([]string{}, toolAllow...)
	return append(merged, "telegram_manager")
}

func (c *Channel) transcribeMediaAudio(ctx context.Context, m MediaInfo) (string, error) {
	if c.audioMgr == nil {
		return "", nil
	}

	sttCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sttCtx = audio.WithChannel(sttCtx, c.Type())

	res, err := c.audioMgr.Transcribe(sttCtx, audio.STTInput{
		FilePath: m.FilePath,
		MimeType: telegramAudioSTTMime(m.ContentType),
		Filename: m.FileName,
	}, audio.STTOptions{})
	if err != nil {
		return "", err
	}
	if res == nil || strings.TrimSpace(res.Text) == "" {
		return "", nil
	}
	return res.Text, nil
}

func telegramAudioSTTMime(contentType string) string {
	mime := strings.TrimSpace(contentType)
	if mime == "" || strings.EqualFold(mime, "application/octet-stream") {
		return "audio/ogg"
	}
	return mime
}
