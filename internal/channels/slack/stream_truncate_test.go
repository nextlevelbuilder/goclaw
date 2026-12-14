package slack

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	slackapi "github.com/slack-go/slack"
)

// A streamed reply longer than maxMessageLen is cut before chat.update; the cut
// must not leave half of a multi-byte character at the end of the text.
func TestSlackStreamUpdateTruncatesOnRuneBoundary(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sent = r.FormValue("text")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"channel":"C1","ts":"1.1"}`))
	}))
	defer srv.Close()

	s := &slackStream{
		api:       slackapi.New("xoxb-test", slackapi.OptionAPIURL(srv.URL+"/")),
		channelID: "C1",
		msgTS:     "1.1",
	}
	// 3 bytes per rune: maxMessageLen (4000) is not a multiple of 3.
	s.Update(t.Context(), strings.Repeat("世", maxMessageLen))

	if sent == "" {
		t.Fatal("chat.update was not called")
	}
	if !utf8.ValidString(sent) {
		t.Fatalf("chat.update text is not valid UTF-8 (ends %q)", sent[len(sent)-8:])
	}
	if !strings.HasSuffix(sent, "...") {
		t.Fatalf("expected truncation marker, got suffix %q", sent[len(sent)-8:])
	}
}
