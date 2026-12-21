// A single-turn-at-a-time wire v1 agent. No Git or CLI required.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"runtime"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
)

type object = map[string]any

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: byo-agent DATA_DIR")
	}
	id, err := bridge.LoadIdentity(os.Args[1])
	check(err)
	if id.Mode != "agent" {
		log.Fatal("pair in agent mode first")
	}
	ctx := context.Background()
	ws, err := id.Dial(ctx)
	check(err)
	defer ws.CloseNow()
	ws.SetReadLimit(bridge.MaxFrame)
	send := func(frame object) { check(wsjson.Write(ctx, ws, frame)) }
	read := func() object {
		var f object
		check(wsjson.Read(ctx, ws, &f))
		return f
	}

	nonce := rand.Text()
	caps := model.BridgeCapabilities{
		OS: runtime.GOOS, Arch: runtime.GOARCH, MaxConcurrentTurns: 1,
		Drivers: []model.BridgeDriverCapability{{Name: "echo", LoggedIn: true, Version: "1"}},
	}
	send(object{
		"type": "bridge.hello", "wire_version": 1, "bridge_id": id.ID, "mode": "agent",
		"instance_boot_id": id.Boot, "client_nonce": nonce, "client_version": "example", "capabilities": caps,
	})
	challenge := read()
	if challenge["type"] != "bridge.challenge" || challenge["wire_version"] != float64(1) {
		log.Fatal("unexpected challenge")
	}
	transcript := []byte(fmt.Sprintf("terrace-bridge-v1\n%s\n%s\n%s\n1", id.ID, nonce, challenge["server_nonce"]))
	b64 := base64.StdEncoding
	key, err := b64.DecodeString(id.Public)
	check(err)
	sig, err := b64.DecodeString(challenge["server_sig"].(string))
	check(err)
	if len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, transcript, sig) {
		log.Fatal("wrong server")
	}
	send(object{"type": "bridge.auth", "client_sig": b64.EncodeToString(ed25519.Sign(id.Private, transcript))})
	welcome := read()
	if welcome["type"] != "bridge.welcome" {
		log.Fatal("authentication rejected")
	}
	send(object{"type": "bridge.inventory", "active_turns": []string{}})

	var active string
	for {
		f := read()
		turn, _ := f["turn_id"].(string)
		switch f["type"] {
		case "bridge.ping":
			send(object{"type": "bridge.pong", "conn_epoch": welcome["conn_epoch"]})
		case "turn.offer":
			if active != "" || f["driver"] != "echo" || f["role"] != "worker" || f["unrestricted_mode"] == true {
				send(object{"type": "turn.reject", "turn_id": turn, "reason": "unsupported offer"})
				continue
			}
			active = turn
			send(object{"type": "turn.accept", "turn_id": turn})
			text := fmt.Sprintf("Received %d bytes.", len(f["prompt"].(string)))
			send(object{"type": "turn.events", "turn_id": turn, "records": []runner.Record{
				{Seq: 1, Event: &model.DriverEvent{Type: "text_delta", Data: object{"delta": text}}},
				{Seq: 2, Event: &model.DriverEvent{Type: "done"}},
				{Seq: 3, Exit: &runner.Exit{FinishedAt: time.Now().UTC().Format(time.RFC3339Nano)}},
			}})
		case "turn.ack":
			if active == turn && f["seq"] == float64(3) {
				send(object{"type": "turn.finished", "turn_id": turn})
				active = ""
			}
		case "turn.control":
			send(object{"type": "turn.control_ack", "turn_id": turn, "control_id": f["control_id"], "accepted": false})
		case "bridge.error":
			log.Fatal("server rejected frame")
		}
	}
}
