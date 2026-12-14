package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/channels"
	"github.com/nextlevelbuilder/goclaw/internal/channels/typing"
)

func TestSendStopsTypingAfterPlaceholderEditSucceeds(t *testing.T) {
	var stopCalled atomic.Bool
	var stopBeforeRequest atomic.Bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Fatalf("unexpected method: %s", r.Method)
		}
		if r.URL.Path != "/channels/channel-1/messages/placeholder-1" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if stopCalled.Load() {
			stopBeforeRequest.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"placeholder-1","channel_id":"channel-1","content":"done"}`))
	}))
	defer server.Close()

	ch := newTestChannel(t, server)

	ctrl := typing.New(typing.Options{
		StopFn: func() error {
			stopCalled.Store(true)
			return nil
		},
	})
	ch.typingCtrls.Store("channel-1", ctrl)
	ch.placeholders.Store("inbound-1", "placeholder-1")

	err := ch.Send(context.Background(), bus.OutboundMessage{
		Channel: "discord",
		ChatID:  "channel-1",
		Content: "done",
		Metadata: map[string]string{
			"placeholder_key": "inbound-1",
		},
	})
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if !stopCalled.Load() {
		t.Fatal("expected typing controller to stop after successful placeholder edit")
	}
	if stopBeforeRequest.Load() {
		t.Fatal("typing controller stopped before placeholder edit request")
	}
	if _, ok := ch.typingCtrls.Load("channel-1"); ok {
		t.Fatal("expected typing controller to be removed after successful delivery")
	}
}

// A byte-offset cut inside a multibyte rune reaches Discord as U+FFFD, because
// json.Marshal replaces invalid UTF-8, so the assertions compare the received text.
func TestSendSplitsPlaceholderReplyOnRuneBoundary(t *testing.T) {
	var got []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		got = append(got, body.Content)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"placeholder-1","channel_id":"channel-1"}`))
	}))
	defer server.Close()

	ch := newTestChannel(t, server)
	ch.placeholders.Store("inbound-1", "placeholder-1")

	content := "a" + strings.Repeat("ệ", 1000) // 3001 bytes, byte 2000 is mid-rune
	err := ch.Send(context.Background(), bus.OutboundMessage{
		Channel:  "discord",
		ChatID:   "channel-1",
		Content:  content,
		Metadata: map[string]string{"placeholder_key": "inbound-1"},
	})
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d messages, want 2", len(got))
	}
	for i, m := range got {
		if !utf8.ValidString(m) || strings.ContainsRune(m, utf8.RuneError) || len(m) > 2000 {
			t.Errorf("message %d is corrupted or too long (%d bytes)", i, len(m))
		}
	}
	if strings.Join(got, "") != content {
		t.Error("delivered text differs from the reply")
	}
}

func TestSendTruncatesMediaCaptionOnRuneBoundary(t *testing.T) {
	var got string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(r.FormValue("payload_json")), &body); err != nil {
			t.Errorf("decode payload_json: %v", err)
		}
		got = body.Content
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"message-1","channel_id":"channel-1"}`))
	}))
	defer server.Close()

	file := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	ch := newTestChannel(t, server)
	err := ch.Send(context.Background(), bus.OutboundMessage{
		Channel: "discord",
		ChatID:  "channel-1",
		Content: "a" + strings.Repeat("ệ", 1000),
		Media:   []bus.MediaAttachment{{URL: file}},
	})
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if want := "a" + strings.Repeat("ệ", 666); got != want {
		t.Errorf("caption = %d bytes, want %d bytes cut on a rune boundary", len(got), len(want))
	}
}

func TestSendKeepsTypingActiveWhenDeliveryFails(t *testing.T) {
	var stopCalled atomic.Bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("unexpected method: %s", r.Method)
		}
		if r.URL.Path != "/channels/channel-1/messages" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	ch := newTestChannel(t, server)

	ctrl := typing.New(typing.Options{
		StopFn: func() error {
			stopCalled.Store(true)
			return nil
		},
	})
	ch.typingCtrls.Store("channel-1", ctrl)

	err := ch.Send(context.Background(), bus.OutboundMessage{
		Channel: "discord",
		ChatID:  "channel-1",
		Content: "done",
	})
	if err == nil {
		t.Fatal("expected Send() to return an error")
	}
	if stopCalled.Load() {
		t.Fatal("typing controller stopped even though Discord delivery failed")
	}
	if stored, ok := ch.typingCtrls.Load("channel-1"); !ok || stored != ctrl {
		t.Fatal("expected typing controller to remain active after delivery failure")
	}
}

func newTestChannel(t *testing.T, server *httptest.Server) *Channel {
	t.Helper()

	prevEndpointChannels := discordgo.EndpointChannels
	discordgo.EndpointChannels = server.URL + "/channels/"
	t.Cleanup(func() {
		discordgo.EndpointChannels = prevEndpointChannels
	})

	session, err := discordgo.New("Bot test-token")
	if err != nil {
		t.Fatalf("discordgo.New() error = %v", err)
	}
	session.Client = server.Client()

	ch := &Channel{
		BaseChannel: channels.NewBaseChannel(channels.TypeDiscord, nil, nil),
		session:     session,
	}
	ch.SetRunning(true)
	return ch
}
