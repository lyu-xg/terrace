#!/usr/bin/env python3
"""Synthetic app-server with two interruptible sleeps in one turn."""
import json
import sys
import time

if sys.argv[1:] == ["--version"]:
    print("codex-cli 0.177.4")
    sys.exit()

turn = {"id": "turn", "status": "inProgress", "items": []}
delay = {"type": "sleep", "id": "pause", "durationMs": 600000}


def notify(method, **params):
    print(json.dumps({"method": method, "params": {"threadId": "thread", **params}}), flush=True)


def item(data, completed=False):
    stamp = time.time_ns() // 1000000
    field = "completedAtMs" if completed else "startedAtMs"
    notify("item/completed" if completed else "item/started", turnId="turn",
           item=data, **{field: stamp})


def reply(key, text, **extra):
    data = {"id": key, "type": "agentMessage", "phase": "commentary", **extra}
    item(dict(data, text=""))
    notify("item/agentMessage/delta", turnId="turn", itemId=key, delta=text)
    item(dict(data, text=text), True)


for line in sys.stdin:
    req = json.loads(line)
    method = req["method"]
    if "id" not in req:
        continue
    if method == "turn/steer":
        item(delay, True)
    result = {"initialize": {"userAgent": "fixture"}, "thread/start": {"thread": {"id": "thread"}},
              "turn/start": {"turn": turn}, "turn/steer": {"turnId": "turn"}}
    print(json.dumps({"id": req["id"], "result": result.get(method, {})}), flush=True)
    if method == "turn/start":
        assert req["params"]["effort"] == "persistent"
        notify("turn/started", turn=turn)
        reply("intro", "I'll check the palette.")
        search = {"id": "lookup", "type": "webSearch", "query": "sample colors"}
        item(search)
        item(search, True)
        reply("guide", "**Choose a color**\n\n1. Open the palette.\n2. Pick a swatch.")
        reply("question", "Which shade?\n\n- Sky\n- Ocean", phase="final_answer", delivery="async",
              questions=[{"title": "Which shade?", "options": ["Sky", "Ocean"]}])
        item(delay)
    elif method == "turn/steer":
        reply("next", "Select **Apply** to save the swatch.")
        delay["id"] = "pause-again"
        item(delay)
    elif method == "turn/interrupt":
        notify("turn/completed", turn=dict(turn, status="interrupted"))
        break
