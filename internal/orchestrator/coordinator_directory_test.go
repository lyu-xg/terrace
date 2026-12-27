package orchestrator

import (
	"errors"
	"strings"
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
	for _, args := range []map[string]any{{"include_resolved": "true"}, {"include_resolved": nil}, {"project": false}, {"extra": true}} {
		var failure *model.AddressError
		if _, err := peerTool(o, a, "list_coordinators", args); !errors.As(err, &failure) || failure.Code != "invalid_argument" {
			t.Fatalf("%v: %v", args, err)
		}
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

func TestCoordinatorDirectoryEdits(t *testing.T) {
	o, store, _, a, b, _ := peerFixture(t)
	peer, err := store.CreateThread(model.Thread{Role: "coordinator", ProjectID: b.ProjectID, Title: "Support"})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := store.CreateThread(model.Thread{ProjectID: b.ProjectID, Title: "Repair"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"set_my_charter", "update_project_description"} {
		for _, bad := range []map[string]any{nil, {"text": false}, {"text": "x", "project": a.ProjectID}, {"text": strings.Repeat("界", 241)}} {
			if _, err := peerTool(o, b, name, bad); err == nil {
				t.Fatalf("%s accepted %v", name, bad)
			}
		}
		if _, err := peerTool(o, worker, name, map[string]any{"text": "wrong"}); err == nil {
			t.Fatalf("worker used %s", name)
		}
	}
	if _, err := peerTool(o, peer, "update_project_description", map[string]any{"text": "wrong"}); err == nil {
		t.Fatal("peer edited project")
	}
	for _, edit := range []struct {
		thread     *model.Thread
		tool, text string
	}{
		{peer, "set_my_charter", "Support automation"}, {b, "set_my_charter", "Release planning"},
		{b, "update_project_description", ""},
	} {
		if _, err := peerTool(o, edit.thread, edit.tool, map[string]any{"text": edit.text}); err != nil {
			t.Fatal(err)
		}
	}
	description := func() string {
		t.Helper()
		value, err := peerTool(o, a, "list_peer_projects", nil)
		if err != nil {
			t.Fatal(err)
		}
		return value.(map[string]any)["projects"].([]map[string]string)[0]["description"]
	}
	if got := description(); got != "Release planning" {
		t.Fatal(got)
	}
	if _, err := peerTool(o, b, "update_project_description", map[string]any{"text": "Release engineering"}); err != nil {
		t.Fatal(err)
	}
	if got := description(); got != "Release engineering" {
		t.Fatal(got)
	}
}
