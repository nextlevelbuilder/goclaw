package zalo

import (
	"context"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/config"
)

func newGroupTestChannel(t *testing.T, cfg config.ZaloConfig) (*Channel, *bus.MessageBus) {
	t.Helper()
	cfg.Token = "t"
	mb := bus.New()
	ch, err := New(cfg, mb, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return ch, mb
}

// consume returns the next inbound message, or ok=false if none arrives soon.
func consume(t *testing.T, mb *bus.MessageBus) (bus.InboundMessage, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	return mb.ConsumeInbound(ctx)
}

func TestIsGroupChat(t *testing.T) {
	tests := []struct {
		name     string
		chatID   string
		fromID   string
		expected bool
	}{
		{"dm: chat id is the sender", "u1", "u1", false},
		{"dm: empty chat id", "", "u1", false},
		{"group: chat id is the group", "g1", "u1", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := &zaloMessage{From: zaloFrom{ID: tt.fromID}, Chat: zaloChat{ID: tt.chatID}}
			if got := isGroupChat(msg); got != tt.expected {
				t.Errorf("isGroupChat = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestGroupMessage_TaggedWithSender(t *testing.T) {
	ch, mb := newGroupTestChannel(t, config.ZaloConfig{GroupPolicy: "open"})

	ch.handleTextMessage(&zaloMessage{
		MessageID: "m1",
		Text:      "@bot hello",
		From:      zaloFrom{ID: "u1", Username: "Nguyen Van A"},
		Chat:      zaloChat{ID: "g1"},
	})

	msg, ok := consume(t, mb)
	if !ok {
		t.Fatal("group message not published")
	}
	if msg.PeerKind != "group" {
		t.Errorf("PeerKind = %q, want group", msg.PeerKind)
	}
	if want := "[From: Nguyen Van A]\n@bot hello"; msg.Content != want {
		t.Errorf("Content = %q, want %q", msg.Content, want)
	}
	if msg.ChatID != "g1" || msg.SenderID != "u1" {
		t.Errorf("ChatID/SenderID = %q/%q, want g1/u1", msg.ChatID, msg.SenderID)
	}
	if msg.Metadata["group_id"] != "g1" {
		t.Errorf("metadata[group_id] = %q, want g1", msg.Metadata["group_id"])
	}
}

func TestGroupMessage_FallsBackToSenderIDWithoutName(t *testing.T) {
	ch, mb := newGroupTestChannel(t, config.ZaloConfig{GroupPolicy: "open"})

	ch.handleTextMessage(&zaloMessage{MessageID: "m1", Text: "hi", From: zaloFrom{ID: "u1"}, Chat: zaloChat{ID: "g1"}})

	msg, ok := consume(t, mb)
	if !ok {
		t.Fatal("group message not published")
	}
	if want := "[From: u1]\nhi"; msg.Content != want {
		t.Errorf("Content = %q, want %q", msg.Content, want)
	}
}

// Groups default to pairing: an unapproved group gets no answer, even when the
// DM policy is open. This keeps a misdetected DM from bypassing access control.
func TestGroupMessage_DefaultPolicyNeedsApproval(t *testing.T) {
	ch, mb := newGroupTestChannel(t, config.ZaloConfig{DMPolicy: "open"})

	ch.handleTextMessage(&zaloMessage{MessageID: "m1", Text: "hi", From: zaloFrom{ID: "u1"}, Chat: zaloChat{ID: "g1"}})

	if msg, ok := consume(t, mb); ok {
		t.Fatalf("unapproved group message was published: %+v", msg)
	}
}

func TestGroupMessage_AllowlistedGroupID(t *testing.T) {
	ch, mb := newGroupTestChannel(t, config.ZaloConfig{GroupPolicy: "allowlist", AllowFrom: config.FlexibleStringSlice{"g1"}})

	ch.handleTextMessage(&zaloMessage{MessageID: "m1", Text: "hi", From: zaloFrom{ID: "u1"}, Chat: zaloChat{ID: "g1"}})
	if _, ok := consume(t, mb); !ok {
		t.Fatal("message from allowlisted group not published")
	}

	ch.handleTextMessage(&zaloMessage{MessageID: "m2", Text: "hi", From: zaloFrom{ID: "u1"}, Chat: zaloChat{ID: "g2"}})
	if msg, ok := consume(t, mb); ok {
		t.Fatalf("message from other group was published: %+v", msg)
	}
}

func TestDirectMessage_Unchanged(t *testing.T) {
	ch, mb := newGroupTestChannel(t, config.ZaloConfig{DMPolicy: "open"})

	ch.handleTextMessage(&zaloMessage{MessageID: "m1", Text: "hi", From: zaloFrom{ID: "u1", Username: "A"}, Chat: zaloChat{ID: "u1"}})

	msg, ok := consume(t, mb)
	if !ok {
		t.Fatal("DM not published")
	}
	if msg.PeerKind != "direct" || msg.Content != "hi" {
		t.Errorf("PeerKind/Content = %q/%q, want direct/hi", msg.PeerKind, msg.Content)
	}
	if _, has := msg.Metadata["group_id"]; has {
		t.Error("DM has group_id metadata")
	}
}
