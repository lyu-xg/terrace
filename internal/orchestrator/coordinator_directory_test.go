package orchestrator

import (
	"errors"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestCoordinatorDiscovery(t *testing.T) {
	o, store, _, a, b, _ := peerFixture(t)
	worker, err := store.CreateThread(model.Thread{Role: "worker", ProjectID: a.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peerTool(o, worker, "list_coordinators", nil); err == nil {
		t.Fatal("worker accessed Coordinator directory")
	}
	for _, args := range []map[string]any{{"project": 42}, {"project": ""}, {"project": "missing"}, {"unknown": true}} {
		var failure *model.AddressError
		if _, err := peerTool(o, a, "list_coordinators", args); !errors.As(err, &failure) {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for _, test := range []struct {
		args map[string]any
		want string
	}{{nil, a.ID}, {map[string]any{"project": "Birch"}, b.ID}} {
		raw, err := peerTool(o, a, "list_coordinators", test.args)
		if err != nil {
			t.Fatal(err)
		}
		rows := raw.(model.CoordinatorDirectory).Coordinators
		if len(rows) != 1 || rows[0].ThreadID != test.want {
			t.Fatal(rows)
		}
	}
}
