package slack

import (
	"testing"
	"time"
)

func TestShouldRespondInGroup(t *testing.T) {
	const (
		botID     = "U_BOT"
		channelID = "C12345"
		threadTS  = "1700000000.000100"
	)

	tests := []struct {
		name           string
		eventText      string
		threadTS       string
		threadTTL      time.Duration
		participatedAt *time.Time
		want           bool
		wantEvicted    bool
	}{
		{
			name:      "direct mention in channel responds",
			eventText: "<@U_BOT> please help with X",
			want:      true,
		},
		{
			name:      "thread reply without mention and thread_ttl=0 stays silent even if root mentioned bot",
			eventText: "<@U_ALICE> do you have more info?",
			threadTS:  threadTS,
			threadTTL: 0,
			want:      false,
		},
		{
			name:           "thread reply with thread_ttl=0 stays silent even if bot previously participated",
			eventText:      "human-to-human follow-up",
			threadTS:       threadTS,
			threadTTL:      0,
			participatedAt: ptrTime(time.Now()),
			want:           false,
		},
		{
			name:           "thread reply within active participation TTL auto-replies",
			eventText:      "follow-up question",
			threadTS:       threadTS,
			threadTTL:      5 * time.Minute,
			participatedAt: ptrTime(time.Now().Add(-1 * time.Minute)),
			want:           true,
		},
		{
			name:           "thread reply after expired participation TTL stays silent and evicts cache entry",
			eventText:      "late follow-up",
			threadTS:       threadTS,
			threadTTL:      5 * time.Minute,
			participatedAt: ptrTime(time.Now().Add(-10 * time.Minute)),
			want:           false,
			wantEvicted:    true,
		},
		{
			name:      "thread reply mentioning bot responds regardless of TTL",
			eventText: "hey <@U_BOT> check this too",
			threadTS:  threadTS,
			threadTTL: 0,
			want:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch := &Channel{
				botUserID: botID,
				threadTTL: tc.threadTTL,
			}
			participKey := channelID + ":particip:" + tc.threadTS
			if tc.participatedAt != nil {
				ch.threadParticip.Store(participKey, *tc.participatedAt)
			}

			got := ch.shouldRespondInGroup(tc.eventText, channelID, tc.threadTS)
			if got != tc.want {
				t.Fatalf("shouldRespondInGroup(%q, %q, %q) = %v, want %v", tc.eventText, channelID, tc.threadTS, got, tc.want)
			}
			if tc.wantEvicted {
				if _, ok := ch.threadParticip.Load(participKey); ok {
					t.Errorf("expected expired participation entry %q to be evicted", participKey)
				}
			}
		})
	}
}

func ptrTime(v time.Time) *time.Time { return &v }
