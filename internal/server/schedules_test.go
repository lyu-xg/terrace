package server

import (
	"os"
	"strings"
	"testing"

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
	f.raw("POST", path+"/run", nil, h, 409)
	f.raw("DELETE", path, nil, h, 200)
	f.request("GET", path+"/runs", nil, 404)
}
