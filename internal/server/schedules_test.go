package server

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestProjectSchedulesAPI(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Example", f.cfg.WorkspaceScanRoot)
	pathOther, err := os.MkdirTemp(f.cfg.WorkspaceScanRoot, "other")
	must(t, err)
	other := f.project("Other", pathOther)
	base := "/api/projects/" + p.Project.ID + "/schedules"
	h := map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": f.web.URL, "Content-Type": "application/json"}
	const body = `{"name":"Example","enabled":true,"trigger_kind":"interval","interval_seconds":300}`
	f.raw("POST", base, strings.NewReader(body), nil, 403)
	for _, invalid := range []string{strings.Replace(body, "300", "299", 1), strings.Replace(body, "{", `{"cause_json":{},`, 1), strings.Replace(body, "{", `{"driver":"agy","model":"fake",`, 1), `{"name":"x","trigger_kind":"event","event_kind":"thread.updated"}`} {
		f.raw("POST", base, strings.NewReader(invalid), h, 400)
	}
	data, _ := f.raw("POST", base, strings.NewReader(body), h, 200)
	s := decodeResponse[struct{ Schedule model.Schedule }](t, data).Schedule
	f.request("GET", base, nil, 200)
	f.request("GET", "/api/projects/"+other.Project.ID+"/schedules/"+s.ID+"/runs", nil, 404)
	path := base + "/" + s.ID
	f.raw("POST", path+"/run", strings.NewReader(`{"cause_json":"forged"}`), h, 400)
	f.raw("POST", path+"/run", strings.NewReader("{}"), h, 200)
	data, _ = f.raw("GET", path+"/runs", nil, h, 200)
	if strings.Contains(string(data), "cause") || !strings.Contains(string(data), `"quiet"`) {
		t.Fatal(string(data))
	}
	f.raw("PATCH", path, strings.NewReader(`{"enabled":false,"expected_revision":1}`), h, 200)
	f.raw("PATCH", path, strings.NewReader(`{"enabled":true,"expected_revision":1}`), h, 409)
	data, _ = f.raw("PATCH", path, strings.NewReader(`{"trigger_kind":"event","event_kind":"task.blocked"}`), h, 200)
	event := decodeResponse[struct{ Schedule model.Schedule }](t, data).Schedule
	if event.Interval != nil || event.Event == nil || *event.Event != "task.blocked" {
		t.Fatal(event)
	}
	f.raw("PATCH", path, strings.NewReader(`{"trigger_kind":"interval","event_kind":"task.blocked","interval_seconds":600}`), h, 400)
	data, _ = f.raw("PATCH", path, strings.NewReader(`{"trigger_kind":"interval","interval_seconds":600}`), h, 200)
	interval := decodeResponse[struct{ Schedule model.Schedule }](t, data).Schedule
	if interval.Event != nil || interval.Interval == nil || *interval.Interval != 600 {
		t.Fatal(interval)
	}
	f.raw("POST", path+"/run", nil, h, 409)
	f.raw("DELETE", path, nil, h, 200)
	f.request("GET", path+"/runs", nil, 404)
}

func TestScheduleReadOnlyViewer(t *testing.T) {
	f := setup(t, func(c *config.Config) { c.RequireSSO = true }, "")
	p, _, err := f.store.CreateProject(model.Project{Name: "Example", WorkspacePath: t.TempDir()})
	must(t, err)
	interval := 600
	s, err := f.store.SaveSchedule(p.ID, "", 0, model.ScheduleConfig{Name: "Monitor", Enabled: true, Trigger: "interval", Interval: &interval}, time.Now())
	must(t, err)
	_, err = f.s.orch.RunSchedule(*s)
	must(t, err)
	auth := map[string]string{"X-SSO-User": "Fixture", "X-SSO-Sub": "sso:fixture", "Sec-Fetch-Site": "same-origin", "Origin": f.web.URL, "Content-Type": "application/json"}
	base := "/api/projects/" + p.ID + "/schedules"
	path := base + "/" + s.ID
	f.raw("GET", base, nil, auth, 200)
	f.raw("HEAD", base, nil, auth, 200)
	data, _ := f.raw("GET", path+"/runs", nil, auth, 200)
	if !strings.Contains(string(data), `"quiet"`) {
		t.Fatal(string(data))
	}
	for _, request := range []struct{ method, path string }{{"POST", base}, {"PATCH", path}, {"POST", path + "/run"}, {"DELETE", path}} {
		f.raw(request.method, request.path, strings.NewReader("{}"), auth, 403)
	}
	th, err := f.store.CreateThread(model.Thread{ID: "thr_heartbeat_" + s.ID, ProjectID: p.ID})
	must(t, err)
	f.raw("POST", "/api/threads/"+th.ID+"/read", strings.NewReader("{}"), auth, 404)
}
