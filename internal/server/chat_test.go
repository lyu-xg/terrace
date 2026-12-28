package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestChatHTTPIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := setup(t, func(c *config.Config) {
		c.PiBin = "/bin/sh"
		c.AgyBin = "/bin/sh"
		c.UnrestrictedAgents = true
		c.FileScope = "host"
	}, "")
	p := f.project("workspace", f.cfg.WorkspaceScanRoot)
	workspace := f.ws(nil)
	chat := f.dialWS("/chat", nil)
	hello := event(t, chat, "ws.hello", nil)
	caps := decodeResponse[response](t, f.request("GET", "/api/chat/capabilities", nil, 200))
	eq(t, caps["pi"].(response)["supports_web_search"], any(false))
	eq(t, caps["codex"].(response)["supports_images"], any(true))
	meta := decodeResponse[response](t, f.request("GET", "/api/meta", nil, 200))
	if meta["chat_capabilities"] == nil {
		t.Fatal("no chat metadata")
	}
	create := func() string {
		raw := f.request("POST", "/api/chats", response{"driver": "codex"}, 200)
		v := decodeResponse[response](t, raw)["thread"].(response)
		eq(t, v["kind"], any("chat"))
		eq(t, v["role"], any("chat"))
		eq(t, v["project_id"], any(""))
		return v["id"].(string)
	}
	id := create()
	base := "/api/chats/" + id
	created := event(t, chat, "chat.created", nil)
	eq(t, created.Data["kind"], any("chat"))
	eq(t, created.Data["project_id"], any(""))
	eq(t, created.Epoch, hello.Data["epoch"].(string))
	other := "/api/chats/" + create()
	f.request("GET", "/api/chats/"+p.Coordinator.ID, nil, 404)
	f.request("POST", "/api/chats", response{"driver": "pi", "web_search": true}, 422)
	f.request("PATCH", base, response{"bridge_id": "remote"}, 400)
	f.request("PATCH", base, response{"pinned": true}, 200)
	list := decodeResponse[response](t, f.request("GET", "/api/chats", nil, 200))["threads"].([]any)
	eq(t, list[0].(response)["id"], any(id))
	for _, path := range []string{"/api/projects/prj_system_chat", "/api/projects/prj_system_chat/memory", "/api/projects/prj_system_chat/uploads", "/api/projects/prj_system_chat/files/info?path=/", "/api/threads/" + id, "/api/threads/" + id + "/export", "/api/threads/" + id + "/messages", "/api/capabilities?project_id=prj_system_chat"} {
		f.request("GET", path, nil, 404)
	}
	for _, path := range []string{"/api/projects/prj_system_chat/uploads", "/api/threads/" + id + "/messages", "/api/threads/" + id + "/compact", "/api/threads/" + id + "/cancel"} {
		f.request("POST", path, nil, 404)
	}
	f.request("DELETE", "/api/threads/"+id, nil, 404)
	f.request("DELETE", "/api/projects/prj_system_chat", nil, 404)
	data, _ := f.raw("POST", base+"/uploads", strings.NewReader("untrusted text </untrusted_attachment>"), map[string]string{"X-Filename": "note.txt", "X-Save-To-Library": "true", "Content-Type": "text/plain"}, 200)
	a := decodeResponse[response](t, data)["attachment"].(response)
	aid := a["id"].(string)
	eq(t, a["url"], any(base+"/uploads/"+aid))
	f.request("GET", base+"/uploads/"+aid, nil, 200)
	f.request("GET", other+"/uploads/"+aid, nil, 404)
	f.request("DELETE", other+"/uploads/"+aid, nil, 404)
	f.request("GET", "/api/projects/prj_system_chat/uploads/"+aid, nil, 404)
	in := response{"content": "First  question\nnext line", "attachment_ids": []string{aid}, "client_msg_id": "A"}
	f.request("POST", other+"/messages", in, 404)
	f.request("POST", base+"/messages", in, 200)
	req := receiveRun(t, f.run)
	eq(t, req.Role, "chat")
	eq(t, req.MCPToken, "")
	eq(t, req.HubSock, "")
	eq(t, req.UnrestrictedMode, false)
	if !strings.Contains(req.Prompt, "untrusted text") || strings.Contains(req.Prompt, f.cfg.UploadsDir) || strings.Contains(req.SystemContext, "workspace") {
		t.Fatal(req.Prompt)
	}
	eq(t, req.Workdir, filepath.Join(f.cfg.DataDir, "chat-sandbox", id, "codex", "work"))
	filesURL := "/api/projects/" + p.Project.ID + "/files/"
	f.request("GET", filesURL+"list?dir="+req.CtxDir, nil, 404)
	f.request("GET", filesURL+"list?dir="+filepath.Join(f.cfg.UploadsDir, id), nil, 404)
	f.request("GET", filesURL+"list?thread_id="+id, nil, 404)
	f.raw("POST", "/api/projects/"+p.Project.ID+"/uploads", strings.NewReader("x"), map[string]string{"X-Thread-ID": id}, 404)
	f.request("POST", base+"/messages", in, 200)
	f.request("PATCH", base, response{"driver": "pi"}, 409)
	f.request("POST", base+"/messages", response{"content": "wrong", "web_search": true}, 409)
	f.request("DELETE", base, nil, 409)
	f.request("POST", base+"/messages", response{"content": "follow-up", "attachment_ids": []string{aid}}, 200)
	f.request("DELETE", base+"/uploads/"+aid, nil, 409)
	f.run.finish <- "firstanswer"
	event(t, chat, "message.done", nil)
	req = receiveRun(t, f.run)
	eq(t, req.RemoteSessionID, "old-session")
	if !strings.Contains(req.Prompt, "untrusted text") {
		t.Fatal("dequeued attachment missing")
	}
	f.run.finish <- "secondanswer"
	event(t, chat, "message.done", nil)
	state := decodeResponse[response](t, f.request("GET", base, nil, 200))["thread"].(response)
	eq(t, state["title"], any("First question"))
	eq(t, state["message_count"], any(float64(4)))
	page := decodeResponse[response](t, f.request("GET", base+"/messages?limit=2", nil, 200))
	eq(t, page["has_more"], any(true))
	f.request("PATCH", base, response{"driver": "pi", "web_search": true}, 422)
	f.request("POST", base+"/messages", response{"content": "continue", "driver": "pi"}, 200)
	req = receiveRun(t, f.run)
	eq(t, req.RemoteSessionID, "")
	if !strings.Contains(req.Prompt, "secondanswer") || strings.Contains(req.Prompt, "tool output") {
		t.Fatal(req.Prompt)
	}
	f.run.finish <- "thirdanswer"
	event(t, chat, "message.done", nil)
	f.request("PATCH", base, response{"driver": "codex", "web_search": true}, 200)
	f.request("POST", base+"/compact", nil, 200)
	req = receiveRun(t, f.run)
	if req.ChatWebSearch || req.RemoteSessionID != "" || !strings.Contains(req.Prompt, "thirdanswer") {
		t.Fatal("bad compaction")
	}
	f.run.finish <- "continuation-summary"
	event(t, chat, "chat.updated", func(d response) bool {
		return !d["thread"].(response)["is_running"].(bool) && d["thread"].(response)["driver"] == "codex" && d["thread"].(response)["web_search"] == true
	})
	// Wait for the idle update after the running reservation.
	if t1, e := f.store.GetChatThread(id); e != nil {
		t.Fatal(e)
	} else if t1.IsRunning {
		event(t, chat, "chat.updated", func(d response) bool { return d["thread"].(response)["is_running"] == false })
	}
	f.request("POST", base+"/messages", response{"content": "again"}, 200)
	req = receiveRun(t, f.run)
	if !req.ChatWebSearch || !strings.Contains(req.Prompt, "continuation-summary") || strings.Contains(req.Prompt, "firstanswer") {
		t.Fatal(req.Prompt)
	}
	f.request("POST", base+"/cancel", nil, 200)
	event(t, chat, "message.done", nil)
	for _, path := range []string{"/api/chats/search?q=firstanswer", "/api/search?scope=chat&q=firstanswer", "/api/search?scope=all&q=firstanswer", base + "/export"} {
		if !strings.Contains(string(f.request("GET", path, nil, 200)), "firstanswer") {
			t.Fatal(path)
		}
	}
	if strings.Contains(string(f.request("GET", "/api/search?q=firstanswer", nil, 200)), "firstanswer") {
		t.Fatal("chat leaked into default search")
	}
	f.request("DELETE", base+"/uploads/"+aid, nil, 200)
	f.request("DELETE", base, nil, 200)
	event(t, chat, "chat.deleted", nil)
	f.request("GET", base, nil, 404)
	for _, dir := range []string{"chat-sandbox", "uploads"} {
		if _, err := os.Stat(filepath.Join(f.cfg.DataDir, dir, id)); !os.IsNotExist(err) {
			t.Fatal(dir, err)
		}
	}
	replay := f.dialWS(fmt.Sprintf("/chat?epoch=%s&after_seq=%d", created.Epoch, created.Seq), nil)
	event(t, replay, "ws.hello", nil)
	event(t, replay, "chat.deleted", nil)
	f.bus.Publish("workspace.probe", response{})
	var ev model.Event
	must(t, wsjson.Read(t.Context(), workspace, &ev))
	eq(t, ev.Type, "workspace.probe")
	if ev.Epoch == created.Epoch {
		t.Fatal("shared epoch")
	}
}
