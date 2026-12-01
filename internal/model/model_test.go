package model_test

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
	_ "modernc.org/sqlite"
)

func TestModelJSONTagsAndSQLiteFTS5(t *testing.T) {
	th := model.Thread{
		ID:                "thr_1",
		ProjectID:         "proj_1",
		Role:              "worker",
		Title:             "Test",
		LastReadMessageID: "msg_1",
		IsRunning:         true,
		LivePreview:       "working",
	}
	raw, err := json.Marshal(th)
	if err != nil {
		t.Fatalf("marshal thread: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal thread: %v", err)
	}
	for _, key := range []string{"id", "project_id", "last_read_message_id", "is_running", "live_preview"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("missing expected JSON key %q in %s", key, string(raw))
		}
	}

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	if _, err := db.Exec(`CREATE VIRTUAL TABLE docs_fts USING fts5(title, body);
		INSERT INTO docs_fts (title, body) VALUES ('Terrace', 'Go migration with FTS5 works cleanly');`); err != nil {
		t.Fatalf("fts5 create/insert failed: %v", err)
	}
	var got string
	if err := db.QueryRow(`SELECT title FROM docs_fts WHERE docs_fts MATCH '"FTS5"*'`).Scan(&got); err != nil {
		t.Fatalf("fts5 query failed: %v", err)
	}
	if got != "Terrace" {
		t.Fatalf("unexpected fts5 match: %q", got)
	}
}

func TestValidProjectThemeColorAndJSON(t *testing.T) {
	for _, valid := range []string{"", "pine", "blue", "indigo", "violet", "rose", "amber", "teal", "stone"} {
		if !model.ValidProjectThemeColor(valid) {
			t.Fatalf("expected ValidProjectThemeColor(%q) = true", valid)
		}
	}
	for _, invalid := range []string{"PINE", " pine ", "green", "#2563eb", "magenta", "auto"} {
		if model.ValidProjectThemeColor(invalid) {
			t.Fatalf("expected ValidProjectThemeColor(%q) = false", invalid)
		}
	}

	rawProject, err := json.Marshal(model.Project{ID: "proj_1", Name: "Demo", ThemeColor: ""})
	if err != nil {
		t.Fatalf("marshal project: %v", err)
	}
	var decodedProject map[string]any
	if err := json.Unmarshal(rawProject, &decodedProject); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	gotColor, ok := decodedProject["theme_color"]
	if !ok || gotColor != "" {
		t.Fatalf("expected explicit empty theme_color in Project JSON, got ok=%v value=%#v raw=%s", ok, gotColor, rawProject)
	}

	rawEmptyPatch, err := json.Marshal(model.ProjectPatch{})
	if err != nil {
		t.Fatalf("marshal empty patch: %v", err)
	}
	var decodedEmptyPatch map[string]any
	if err := json.Unmarshal(rawEmptyPatch, &decodedEmptyPatch); err != nil {
		t.Fatalf("unmarshal empty patch: %v", err)
	}
	if _, exists := decodedEmptyPatch["theme_color"]; exists {
		t.Fatalf("expected nil ThemeColor to be omitted from ProjectPatch JSON, got %s", rawEmptyPatch)
	}

	empty := ""
	rawResetPatch, err := json.Marshal(model.ProjectPatch{ThemeColor: &empty})
	if err != nil {
		t.Fatalf("marshal reset patch: %v", err)
	}
	var decodedResetPatch map[string]any
	if err := json.Unmarshal(rawResetPatch, &decodedResetPatch); err != nil {
		t.Fatalf("unmarshal reset patch: %v", err)
	}
	if v, exists := decodedResetPatch["theme_color"]; !exists || v != "" {
		t.Fatalf("expected explicit empty ThemeColor in ProjectPatch JSON, got exists=%v value=%#v raw=%s", exists, v, rawResetPatch)
	}
}

func TestValidCoordinatorRunningModeAndJSON(t *testing.T) {
	for _, valid := range []string{model.CoordinatorRunningModeSteer, model.CoordinatorRunningModeQueue} {
		if !model.ValidCoordinatorRunningMode(valid) {
			t.Fatalf("expected ValidCoordinatorRunningMode(%q) = true", valid)
		}
	}
	for _, invalid := range []string{"", "auto", "STEER", " steer ", "QUEUE", "invalid"} {
		if model.ValidCoordinatorRunningMode(invalid) {
			t.Fatalf("expected ValidCoordinatorRunningMode(%q) = false", invalid)
		}
	}

	rawProject, err := json.Marshal(model.Project{
		ID:                     "proj_1",
		Name:                   "Demo",
		CoordinatorRunningMode: model.CoordinatorRunningModeSteer,
	})
	if err != nil {
		t.Fatalf("marshal project: %v", err)
	}
	var decodedProject map[string]any
	if err := json.Unmarshal(rawProject, &decodedProject); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	if mode, ok := decodedProject["coordinator_running_mode"]; !ok || mode != "steer" {
		t.Fatalf("expected coordinator_running_mode=\"steer\" in Project JSON, got ok=%v value=%#v raw=%s", ok, mode, rawProject)
	}

	rawEmptyPatch, err := json.Marshal(model.ProjectPatch{})
	if err != nil {
		t.Fatalf("marshal empty patch: %v", err)
	}
	var decodedEmptyPatch map[string]any
	if err := json.Unmarshal(rawEmptyPatch, &decodedEmptyPatch); err != nil {
		t.Fatalf("unmarshal empty patch: %v", err)
	}
	if _, exists := decodedEmptyPatch["coordinator_running_mode"]; exists {
		t.Fatalf("expected nil CoordinatorRunningMode to be omitted from ProjectPatch JSON, got %s", rawEmptyPatch)
	}

	queueMode := model.CoordinatorRunningModeQueue
	rawSetPatch, err := json.Marshal(model.ProjectPatch{CoordinatorRunningMode: &queueMode})
	if err != nil {
		t.Fatalf("marshal set patch: %v", err)
	}
	var decodedSetPatch map[string]any
	if err := json.Unmarshal(rawSetPatch, &decodedSetPatch); err != nil {
		t.Fatalf("unmarshal set patch: %v", err)
	}
	if v, exists := decodedSetPatch["coordinator_running_mode"]; !exists || v != "queue" {
		t.Fatalf("expected coordinator_running_mode=\"queue\" in ProjectPatch JSON, got exists=%v value=%#v raw=%s", exists, v, rawSetPatch)
	}
}

func TestProjectEffortJSON(t *testing.T) {
	rawProject, err := json.Marshal(model.Project{
		ID:                "proj_1",
		Name:              "Demo",
		CoordinatorEffort: "",
		WorkerEffort:      "high",
	})
	if err != nil {
		t.Fatalf("marshal project: %v", err)
	}
	var decodedProject map[string]any
	if err := json.Unmarshal(rawProject, &decodedProject); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	if v, ok := decodedProject["coordinator_effort"]; !ok || v != "" {
		t.Fatalf("expected explicit empty coordinator_effort in Project JSON, got ok=%v value=%#v raw=%s", ok, v, rawProject)
	}
	if v, ok := decodedProject["worker_effort"]; !ok || v != "high" {
		t.Fatalf("expected worker_effort=\"high\" in Project JSON, got ok=%v value=%#v raw=%s", ok, v, rawProject)
	}

	rawEmptyPatch, err := json.Marshal(model.ProjectPatch{})
	if err != nil {
		t.Fatalf("marshal empty patch: %v", err)
	}
	var decodedEmptyPatch map[string]any
	if err := json.Unmarshal(rawEmptyPatch, &decodedEmptyPatch); err != nil {
		t.Fatalf("unmarshal empty patch: %v", err)
	}
	for _, key := range []string{"coordinator_effort", "worker_effort"} {
		if _, exists := decodedEmptyPatch[key]; exists {
			t.Fatalf("expected nil %s to be omitted from ProjectPatch JSON, got %s", key, rawEmptyPatch)
		}
	}

	empty := ""
	medium := "medium"
	rawSetPatch, err := json.Marshal(model.ProjectPatch{CoordinatorEffort: &empty, WorkerEffort: &medium})
	if err != nil {
		t.Fatalf("marshal effort patch: %v", err)
	}
	var decodedSetPatch map[string]any
	if err := json.Unmarshal(rawSetPatch, &decodedSetPatch); err != nil {
		t.Fatalf("unmarshal effort patch: %v", err)
	}
	if v, exists := decodedSetPatch["coordinator_effort"]; !exists || v != "" {
		t.Fatalf("expected explicit empty coordinator_effort in ProjectPatch JSON, got exists=%v value=%#v raw=%s", exists, v, rawSetPatch)
	}
	if v, exists := decodedSetPatch["worker_effort"]; !exists || v != "medium" {
		t.Fatalf("expected worker_effort=\"medium\" in ProjectPatch JSON, got exists=%v value=%#v raw=%s", exists, v, rawSetPatch)
	}
}
