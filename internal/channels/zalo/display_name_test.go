package zalo

import (
	"context"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/bus"
	"github.com/nextlevelbuilder/goclaw/internal/config"
)

// The sender's Zalo display name travels in metadata["display_name"], which
// the gateway consumer writes into channel_contacts for the Nodes page.
func TestHandleTextMessage_ForwardsDisplayName(t *testing.T) {
	mb := bus.New()
	ch, err := New(config.ZaloConfig{Token: "t", DMPolicy: "open"}, mb, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch.handleTextMessage(&zaloMessage{
		MessageID: "m1",
		Text:      "hello",
		From:      zaloFrom{ID: "u1", Username: "Nguyen Van A"},
		Chat:      zaloChat{ID: "u1"},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	msg, ok := mb.ConsumeInbound(ctx)
	if !ok {
		t.Fatal("no inbound message published")
	}
	if got := msg.Metadata["display_name"]; got != "Nguyen Van A" {
		t.Errorf("metadata[display_name] = %q, want %q", got, "Nguyen Van A")
	}
}

func TestHandleTextMessage_NoDisplayNameKeyWhenEmpty(t *testing.T) {
	mb := bus.New()
	ch, err := New(config.ZaloConfig{Token: "t", DMPolicy: "open"}, mb, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ch.handleTextMessage(&zaloMessage{
		MessageID: "m2",
		Text:      "hello",
		From:      zaloFrom{ID: "u2"},
		Chat:      zaloChat{ID: "u2"},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	msg, ok := mb.ConsumeInbound(ctx)
	if !ok {
		t.Fatal("no inbound message published")
	}
	if _, has := msg.Metadata["display_name"]; has {
		t.Errorf("metadata has display_name %q, want no key", msg.Metadata["display_name"])
	}
}
