package zalo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/store"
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
		chatType string
		chatID   string
		fromID   string
		expected bool
	}{
		{"chat_type GROUP", "GROUP", "zgr-1", "u1", true},
		{"chat_type PRIVATE wins over differing IDs", "PRIVATE", "c1", "u1", false},
		{"chat_type is case-insensitive", "group", "zgr-1", "u1", true},
		{"no chat_type, dm: chat id is the sender", "", "u1", "u1", false},
		{"no chat_type, dm: empty chat id", "", "", "u1", false},
		{"no chat_type, group: chat id is the group", "", "g1", "u1", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := &zaloMessage{From: zaloFrom{ID: tt.fromID}, Chat: zaloChat{ID: tt.chatID, Type: tt.chatType}}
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

// fakePairing records RequestPairing calls; other PairingStore methods are
// not used by these tests and panic through the nil embedded interface.
type fakePairing struct {
	store.PairingStore
	requests []fakePairingRequest
}

type fakePairingRequest struct {
	senderID string
	meta     map[string]string
}

func (f *fakePairing) IsPaired(context.Context, string, string) (bool, error) { return false, nil }

func (f *fakePairing) RequestPairing(_ context.Context, senderID, _, _, _ string, meta map[string]string) (string, error) {
	f.requests = append(f.requests, fakePairingRequest{senderID, meta})
	return "CODE1234", nil
}

// Zalo gives no group name, so the group pairing request keeps the name of
// the member who asked, for the Nodes page.
func TestGroupPairing_StoresRequester(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer srv.Close()
	ch := newTestChannel(t, srv.URL)
	fp := &fakePairing{}
	ch.SetPairingService(fp)
	ch.groupPolicy = "pairing"

	ch.handleTextMessage(&zaloMessage{
		MessageID: "m1",
		Text:      "@bot hi",
		From:      zaloFrom{ID: "u1", Username: "Nguyen Van A"},
		Chat:      zaloChat{ID: "zgr-1", Type: "GROUP"},
	})

	if len(fp.requests) != 1 {
		t.Fatalf("pairing requests = %d, want 1", len(fp.requests))
	}
	got := fp.requests[0]
	if got.senderID != "group:zgr-1" {
		t.Errorf("senderID = %q, want group:zgr-1", got.senderID)
	}
	if got.meta["requested_by"] != "Nguyen Van A" {
		t.Errorf("meta = %v, want requested_by=Nguyen Van A", got.meta)
	}
	if _, has := got.meta["display_name"]; has {
		t.Errorf("group request must not carry the member as display_name: %v", got.meta)
	}
}
