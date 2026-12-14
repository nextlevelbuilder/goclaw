package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"

	"github.com/nextlevelbuilder/goclaw/internal/systemmessages"
)

// --- Pairing UX ---

// buildPairingReply builds the pairing reply message for unpaired users.
func (c *Channel) buildPairingReply(code string) string {
	return c.SystemMessage("", systemmessages.KeyPairingAccountSimpleRequired, systemmessages.Vars{
		"platform": "Telegram",
		"code":     code,
	})
}

func (c *Channel) buildGroupPairingReply(code string) string {
	return c.SystemMessage("", systemmessages.KeyPairingGroupRequired, systemmessages.Vars{
		"platform": "Telegram",
		"code":     code,
	})
}

// sendPairingReply generates a pairing code and sends the reply to the user.
// Debounces: won't send another reply to the same user within 60 seconds.
// displayName and username are stored in the request metadata so the Nodes
// page can show who is asking: an unpaired sender has no contact row yet.
func (c *Channel) sendPairingReply(ctx context.Context, chatID int64, userID, username, displayName string) {
	ps := c.PairingService()
	if ps == nil {
		return
	}

	if !c.CanSendPairingNotif(userID, pairingReplyDebounce) {
		slog.Debug("pairing reply debounced", "user_id", userID)
		return
	}

	code, err := ps.RequestPairing(ctx, userID, c.Name(), fmt.Sprintf("%d", chatID), "default", pairingSenderMetadata(username, displayName))
	if err != nil {
		slog.Debug("pairing request failed", "user_id", userID, "error", err)
		return
	}

	replyText := c.buildPairingReply(code)
	msg := tu.Message(tu.ID(chatID), replyText)
	if _, err := c.bot.SendMessage(ctx, msg); err != nil {
		slog.Warn("failed to send pairing reply", "chat_id", chatID, "error", err)
	} else {
		c.MarkPairingNotifSent(userID)
		slog.Info("telegram pairing reply sent",
			"user_id", userID, "username", username, "code", code,
		)
	}
}

// sendGroupPairingReply generates a pairing code for a group and sends the reply.
// Debounces: won't send another reply to the same group within 60 seconds.
// messageThreadID should be set for forum groups so the reply lands in the correct topic.
// localKey is the composite key (e.g. "-100123:topic:42") stored as chat_id in the pairing
// request so that the approval notification can be routed to the correct forum topic.
func (c *Channel) sendGroupPairingReply(ctx context.Context, chatID int64, chatIDStr, groupSenderID, localKey string, messageThreadID int, chatTitle string) {
	ps := c.PairingService()
	if ps == nil {
		return
	}

	if !c.CanSendPairingNotif(chatIDStr, pairingReplyDebounce) {
		return
	}

	var meta map[string]string
	if chatTitle != "" {
		meta = map[string]string{"chat_title": chatTitle}
	}
	code, err := ps.RequestPairing(ctx, groupSenderID, c.Name(), localKey, "default", meta)
	if err != nil {
		slog.Debug("group pairing request failed", "chat_id", chatIDStr, "error", err)
		return
	}

	replyText := c.buildGroupPairingReply(code)
	msg := tu.Message(tu.ID(chatID), replyText)
	if messageThreadID > 0 {
		msg.MessageThreadID = messageThreadID
	}
	_, err = c.bot.SendMessage(ctx, msg)
	// Retry without thread ID if topic is hidden/deleted (forum group with General topic removed).
	if err != nil && messageThreadID > 0 && strings.Contains(err.Error(), "thread not found") {
		msg.MessageThreadID = 0
		_, err = c.bot.SendMessage(ctx, msg)
	}
	if err != nil {
		slog.Warn("failed to send group pairing reply", "chat_id", chatIDStr, "error", err)
	} else {
		c.MarkPairingNotifSent(chatIDStr)
		slog.Info("telegram group pairing reply sent", "chat_id", chatIDStr, "code", code)
	}
}

// SendPairingApproved sends the approval notification to a user.
// chatID may contain a topic suffix (e.g. "-100123:topic:42") for forum groups.
func (c *Channel) SendPairingApproved(ctx context.Context, chatID, botName string) error {
	id, err := parseRawChatID(chatID)
	if err != nil {
		return fmt.Errorf("invalid chat ID: %w", err)
	}
	if botName == "" {
		botName = "GoClaw"
	}

	msg := tu.Message(tu.ID(id), c.SystemMessage("", systemmessages.KeyPairingApproved, systemmessages.Vars{
		"app_name": botName,
	}))

	// Extract thread ID from topic/thread suffix for forum groups.
	if idx := strings.Index(chatID, ":topic:"); idx > 0 {
		var threadID int
		fmt.Sscanf(chatID[idx+7:], "%d", &threadID)
		if threadID > 0 {
			msg.MessageThreadID = threadID
		}
	} else if idx := strings.Index(chatID, ":thread:"); idx > 0 {
		var threadID int
		fmt.Sscanf(chatID[idx+8:], "%d", &threadID)
		if threadID > 0 {
			msg.MessageThreadID = threadID
		}
	}

	_, err = c.bot.SendMessage(ctx, msg)
	return err
}

// SyncMenuCommands registers bot commands with Telegram via setMyCommands.
func (c *Channel) SyncMenuCommands(ctx context.Context, commands []telego.BotCommand) error {
	if err := c.bot.DeleteMyCommands(ctx, nil); err != nil {
		slog.Debug("deleteMyCommands failed (may not exist)", "error", err)
	}

	if len(commands) == 0 {
		return nil
	}

	if len(commands) > 100 {
		commands = commands[:100]
	}

	return c.bot.SetMyCommands(ctx, &telego.SetMyCommandsParams{
		Commands: commands,
	})
}

// DefaultMenuCommands returns the default bot menu commands.
func DefaultMenuCommands() []telego.BotCommand {
	return []telego.BotCommand{
		{Command: "start", Description: "Start chatting with the bot"},
		{Command: "help", Description: "Show available commands"},
		{Command: "stop", Description: "Stop current running task"},
		{Command: "stopall", Description: "Stop all running tasks"},
		{Command: "reset", Description: "Reset conversation history"},
		{Command: "status", Description: "Show bot status"},
		{Command: "reactions", Description: "Show reaction emoji legend"},
		{Command: "tasks", Description: "List team tasks"},
		{Command: "task_detail", Description: "View task detail by ID"},
		{Command: "subagents", Description: "List subagent tasks"},
		{Command: "subagent", Description: "View subagent task detail by ID"},
		{Command: "writers", Description: "List file writers for this group"},
		{Command: "addwriter", Description: "Add a file writer (reply to their message)"},
		{Command: "removewriter", Description: "Remove a file writer (reply to their message)"},
		{Command: "croners", Description: "List cron managers for this group"},
		{Command: "addcron", Description: "Add a cron manager (reply to their message)"},
		{Command: "removecron", Description: "Remove a cron manager (reply to their message)"},
	}
}

// pairingSenderMetadata builds the metadata stored with a DM pairing request.
// Empty values are left out; nil is returned when both are empty.
func pairingSenderMetadata(username, displayName string) map[string]string {
	meta := map[string]string{}
	if username != "" {
		meta["username"] = username
	}
	if displayName != "" {
		meta["display_name"] = displayName
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}
