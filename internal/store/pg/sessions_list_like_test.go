package pg

import (
	"context"
	"reflect"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestBuildSessionFilterEscapesLikeWildcards(t *testing.T) {
	ctx := store.WithCrossTenant(context.Background())
	_, args := buildSessionFilter(ctx, store.SessionListOpts{AgentID: "my_bot", Channel: "a%b"}, "")

	want := []any{`agent:my\_bot:%`, `agent:%:a\%b:%`}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %q, want %q", args, want)
	}
}
