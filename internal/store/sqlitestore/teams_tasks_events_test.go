//go:build sqlite || sqliteonly

package sqlitestore

import (
	"encoding/json"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// Most task events carry no extra data, so their data column is NULL. One such
// row must not make the whole event list fail.
func TestSQLiteTeamEvents_NullData(t *testing.T) {
	ts, ctx, teamID, _, _ := seedTeamWithTwoAgents(t)
	task := &store.TeamTaskData{TeamID: teamID, Subject: "task", Status: store.TeamTaskStatusPending, Metadata: map[string]any{"k": "v"}}
	if err := ts.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	want := map[string]string{
		"created": `{}`,
		"failed":  `{"reason":"timeout"}`,
	}
	for eventType, data := range map[string]json.RawMessage{
		"created": nil,
		"failed":  json.RawMessage(`{"reason":"timeout"}`),
	} {
		if err := ts.RecordTaskEvent(ctx, &store.TeamTaskEventData{
			TaskID: task.ID, EventType: eventType, ActorType: "human", ActorID: "user", Data: data,
		}); err != nil {
			t.Fatalf("RecordTaskEvent(%s): %v", eventType, err)
		}
	}

	check := func(name string, events []store.TeamTaskEventData, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(events) != len(want) {
			t.Fatalf("%s returned %d events, want %d", name, len(events), len(want))
		}
		for _, e := range events {
			if string(e.Data) != want[e.EventType] {
				t.Errorf("%s: %s data = %q, want %q", name, e.EventType, e.Data, want[e.EventType])
			}
		}
	}

	events, err := ts.ListTeamEvents(ctx, teamID, 10, 0)
	check("ListTeamEvents", events, err)
	events, err = ts.ListTaskEvents(ctx, task.ID)
	check("ListTaskEvents", events, err)
}
