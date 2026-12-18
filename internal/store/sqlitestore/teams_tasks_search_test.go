//go:build sqlite || sqliteonly

package sqlitestore

import (
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestSQLiteSearchTasksEscapesLikeWildcards(t *testing.T) {
	ts, ctx, teamID, _, _ := seedTeamWithTwoAgents(t)

	tasks := []*store.TeamTaskData{
		{
			TeamID:      teamID,
			Subject:     "deploy_v1",
			Description: "sync_job_alpha",
			Status:      store.TeamTaskStatusPending,
			Metadata:    map[string]any{"k": "v"},
		},
		{
			TeamID:      teamID,
			Subject:     "deployXv1",
			Description: "syncXjobXalpha",
			Status:      store.TeamTaskStatusPending,
			Metadata:    map[string]any{"k": "v"},
		},
	}
	for _, task := range tasks {
		if err := ts.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask %q: %v", task.Subject, err)
		}
	}

	cases := []struct {
		query        string
		wantSubjects []string
	}{
		{query: "deploy_v1", wantSubjects: []string{"deploy_v1"}},
		{query: "sync_job", wantSubjects: []string{"deploy_v1"}},
		{query: "_", wantSubjects: []string{"deploy_v1"}},
	}

	for _, tc := range cases {
		got, err := ts.SearchTasks(ctx, teamID, tc.query, 20, "")
		if err != nil {
			t.Fatalf("SearchTasks(%q): %v", tc.query, err)
		}
		if len(got) != len(tc.wantSubjects) {
			t.Errorf("SearchTasks(%q) returned %d tasks, want %d", tc.query, len(got), len(tc.wantSubjects))
			continue
		}
		if got[0].Subject != tc.wantSubjects[0] {
			t.Errorf("SearchTasks(%q) got subject %q, want %q", tc.query, got[0].Subject, tc.wantSubjects[0])
		}
	}
}
