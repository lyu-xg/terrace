"""Shared fixtures for Chrome tests against the embedded Go server.

Set TERRACE_TEST_BIN to an existing build, or let each test process build once.
Set TERRACE_TEST_DETACHED_TURNS=1 to exercise the detached launcher.
Only the agent CLI is faked. Keyboard viewport dimensions are emulated in Chrome.
"""

from __future__ import annotations

import asyncio
import atexit
import base64
import collections
import json
import os
import re
import select
import signal
import socket
import socketserver
import sqlite3
import struct
import subprocess
import tempfile
import threading
import time
import unittest
import urllib.request
import zlib
from contextlib import asynccontextmanager, closing
from datetime import datetime, timedelta, timezone
from functools import cache
from pathlib import Path
from urllib.error import URLError
from urllib.parse import urlsplit

import websockets

from tests.chrome_cdp import CDPClient, CHROME_BIN


ROOT = Path(__file__).resolve().parents[1]
HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))
# Four seconds of silent VP8 at 128x256. Embedded so Chrome tests only need Go
# and the browser. Generated with FFmpeg from color=c=teal:s=128x256:r=4.
WEBM = base64.b64decode("""
GkXfo59ChoEBQveBAULygQRC84EIQoKEd2VibUKHgQJChYECGFOAZwEAAAAAAAOrEU2bdLpNu4tTq4QVSalmU6yB
oU27i1OrhBZUrmtTrIHGTbuMU6uEElTDZ1OsggERTbuMU6uEHFO7a1OsggOV7AEAAAAAAABZAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAVSalmoCrXsYMPQkBNgIRMYXZmV0GETGF2ZkSJiECvQAAAAAAAFlSua8auAQAAAAAAAD3XgQFz
xYgAAAAAAAAAAZyBACK1nIN1bmSGhVZfVlA4g4EBI+ODhA7msoDgAQAAAAAAAAqwgYC6ggEAmoECElTDZ99zcwEA
AAAAAABVY8CLY8WIAAAAAAAAAAFnyAEAAAAAAAAYRaOHRU5DT0RFUkSHi0xhdmMgbGlidnB4Z8iiRaOIRFVSQVRJ
T05Eh5QwMDowMDowNC4wMDAwMDAwMDAAAB9DtnVCGueBAKPygQAAgJAJAJ0BKoAAAAEARwiFhYiFhIgCAgJ1qgP4
AgaNC1IXaVAsl2vFych77ZOQ99snIe+2TkPfbJyHvtk5D32ych77ZOQ99snIe+2TkPfbJyHvtk5D32rA/vtol/89
M15g/yc//bkf7cj/bkf/tsIAo5qBAPoAUQIABRCsABgAGFgv9AAIgaj5OesAAKOagQH0AFECAAUQrAAYABhYL/QA
CIGo+TnrAACjmoEC7gBRAgAFEKwAGAAYWC/0AAiBqPk56wAAo5qBA+gAUQIABRCsABgAGFgv9AAIgaj5OesAAKOa
gQTiAFECAAUQrAAYABhYL/QACIGo+TnrAACjmoEF3ABRAgAFEKwAGAAYWC/0AAiBqPk56wAAo5mBBtYAMQIABRAQ
FGAAYWC/0AAiBqPk56wAo5qBB9AAUQIABRCsABgAGFgv9AAIgaj5OesAAKOagQjKAFECAAUQrAAYABhYL/QACIGo
+TnrAACjmoEJxABRAgAFEKwAGAAYWC/0AAiBqPk56wAAo5qBCr4AUQIABRCsABgAGFgv9AAIgaj5OesAAKOagQu4
AFECAAUQrAAYABhYL/QACIGo+TnrAACjmoEMsgBRAgAFEKwAGAAYWC/0AAiBqPk56wAAo5qBDawAUQIABRCsABgA
GFgv9AAIgaj5OesAAKOagQ6mAFECAAUQrAAYABhYL/QACIGo+TnrAAAcU7trkbuPs4EAt4r3gQHxggF18IED
""")
# One second of silent H.264 at 128x96 (faststart) in MP4 and QuickTime MOV containers.
MP4 = base64.b64decode("""
AAAAIGZ0eXBpc29tAAACAGlzb21pc28yYXZjMW1wNDEAAANibW9vdgAAAGxtdmhkAAAAAAAAAAAAAAAAAAAD6AAA
A+gAAQAAAQAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAgAAAox0cmFrAAAAXHRraGQAAAADAAAAAAAAAAAAAAABAAAAAAAAA+gAAAAAAAAAAAAA
AAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAAIAAAABgAAAAAAAkZWR0cwAAABxlbHN0
AAAAAAAAAAEAAAPoAAAgAAABAAAAAAIEbWRpYQAAACBtZGhkAAAAAAAAAAAAAAAAAABAAAAAQABVxAAAAAAALWhk
bHIAAAAAAAAAAHZpZGUAAAAAAAAAAAAAAABWaWRlb0hhbmRsZXIAAAABr21pbmYAAAAUdm1oZAAAAAEAAAAAAAAA
AAAAACRkaW5mAAAAHGRyZWYAAAAAAAAAAQAAAAx1cmwgAAAAAQAAAW9zdGJsAAAAv3N0c2QAAAAAAAAAAQAAAK9h
dmMxAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAAAAIAAYABIAAAASAAAAAAAAAABAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAGP//AAAANWF2Y0MBZAAK/+EAGGdkAAqs2UINsBEAAAMAAQAAAwAIDxIllgEABmjr48siwP34
+AAAAAAQcGFzcAAAAAEAAAABAAAAFGJ0cnQAAAAAAAAYkAAAGJAAAAAYc3R0cwAAAAAAAAABAAAABAAAEAAAAAAU
c3RzcwAAAAAAAAABAAAAAQAAAChjdHRzAAAAAAAAAAMAAAABAAAgAAAAAAEAAEAAAAAAAgAAEAAAAAAcc3RzYwAA
AAAAAAABAAAAAQAAAAQAAAABAAAAJHN0c3oAAAAAAAAAAAAAAAQAAALoAAAAEAAAAA0AAAANAAAAFHN0Y28AAAAA
AAAAAQAAA5IAAABidWR0YQAAAFptZXRhAAAAAAAAACFoZGxyAAAAAAAAAABtZGlyYXBwbAAAAAAAAAAAAAAAAC1p
bHN0AAAAJal0b28AAAAdZGF0YQAAAAEAAAAATGF2ZjU4Ljc2LjEwMAAAAAhmcmVlAAADGm1kYXQAAAKtBgX//6nc
Rem95tlIt5Ys2CDZI+7veDI2NCAtIGNvcmUgMTYzIHIzMDYwIDVkYjZhYTYgLSBILjI2NC9NUEVHLTQgQVZDIGNv
ZGVjIC0gQ29weWxlZnQgMjAwMy0yMDIxIC0gaHR0cDovL3d3dy52aWRlb2xhbi5vcmcveDI2NC5odG1sIC0gb3B0
aW9uczogY2FiYWM9MSByZWY9MyBkZWJsb2NrPTE6MDowIGFuYWx5c2U9MHgzOjB4MTEzIG1lPWhleCBzdWJtZT03
IHBzeT0xIHBzeV9yZD0xLjAwOjAuMDAgbWl4ZWRfcmVmPTEgbWVfcmFuZ2U9MTYgY2hyb21hX21lPTEgdHJlbGxp
cz0xIDh4OGRjdD0xIGNxbT0wIGRlYWR6b25lPTIxLDExIGZhc3RfcHNraXA9MSBjaHJvbWFfcXBfb2Zmc2V0PS0y
IHRocmVhZHM9MyBsb29rYWhlYWRfdGhyZWFkcz0xIHNsaWNlZF90aHJlYWRzPTAgbnI9MCBkZWNpbWF0ZT0xIGlu
dGVybGFjZWQ9MCBibHVyYXlfY29tcGF0PTAgY29uc3RyYWluZWRfaW50cmE9MCBiZnJhbWVzPTMgYl9weXJhbWlk
PTIgYl9hZGFwdD0xIGJfYmlhcz0wIGRpcmVjdD0xIHdlaWdodGI9MSBvcGVuX2dvcD0wIHdlaWdodHA9MiBrZXlp
bnQ9MjUwIGtleWludF9taW49NCBzY2VuZWN1dD00MCBpbnRyYV9yZWZyZXNoPTAgcmNfbG9va2FoZWFkPTQwIHJj
PWNyZiBtYnRyZWU9MSBjcmY9MjMuMCBxY29tcD0wLjYwIHFwbWluPTAgcXBtYXg9NjkgcXBzdGVwPTQgaXBfcmF0
aW89MS40MCBhcT0xOjEuMDAAgAAAADNliIQAEv/+6Mn8yynQn0+nDmEgK2nHMI9HTDq9Ryj8eQ+mmdQGfjf+1zu9
48AAdQBpWvEAAAAMQZojbEEP/qpVAICAAAAACUGeQXiCPwAY8QAAAAkBnmJqQQ8ALqA=
""")
MOV = base64.b64decode("""
AAAAFGZ0eXBxdCAgAAACAHF0ICAAAAM5bW9vdgAAAGxtdmhkAAAAAAAAAAAAAAAAAAAD6AAAA+gAAQAAAQAAAAAA
AAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAgAAAqR0cmFrAAAAXHRraGQAAAADAAAAAAAAAAAAAAABAAAAAAAAA+gAAAAAAAAAAAAAAAAAAAAAAAEAAAAA
AAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAAIAAAABgAAAAAAAkZWR0cwAAABxlbHN0AAAAAAAAAAEAAAPo
AAAgAAABAAAAAAIcbWRpYQAAACBtZGhkAAAAAAAAAAAAAAAAAABAAAAAQAB//wAAAAAALWhkbHIAAAAAbWhscnZp
ZGUAAAAAAAAAAAAAAAAMVmlkZW9IYW5kbGVyAAABx21pbmYAAAAUdm1oZAAAAAEAAAAAAAAAAAAAACxoZGxyAAAA
AGRobHJ1cmwgAAAAAAAAAAAAAAAAC0RhdGFIYW5kbGVyAAAAJGRpbmYAAAAcZHJlZgAAAAAAAAABAAAADHVybCAA
AAABAAABW3N0YmwAAACrc3RzZAAAAAAAAAABAAAAm2F2YzEAAAAAAAAAAQAAAABGRk1QAAACAAAAAgAAgABgAEgA
AABIAAAAAAAAAAEWTGF2YzU4LjEzNC4xMDAgbGlieDI2NAAAAAAAAAAAAAAY//8AAAA1YXZjQwFkAAr/4QAYZ2QA
CqzZQg2wEQAAAwABAAADAAgPEiWWAQAGaOvjyyLA/fj4AAAAABBwYXNwAAAAAQAAAAEAAAAYc3R0cwAAAAAAAAAB
AAAABAAAEAAAAAAUc3RzcwAAAAAAAAABAAAAAQAAAChjdHRzAAAAAAAAAAMAAAABAAAgAAAAAAEAAEAAAAAAAgAA
EAAAAAAcc3RzYwAAAAAAAAABAAAAAQAAAAQAAAABAAAAJHN0c3oAAAAAAAAAAAAAAAQAAALoAAAAEAAAAA0AAAAN
AAAAFHN0Y28AAAAAAAAAAQAAA10AAAAhdWR0YQAAABmpc3dyAA1VxExhdmY1OC43Ni4xMDAAAAAId2lkZQAAAxpt
ZGF0AAACrQYF//+p3EXpvebZSLeWLNgg2SPu73gyNjQgLSBjb3JlIDE2MyByMzA2MCA1ZGI2YWE2IC0gSC4yNjQv
TVBFRy00IEFWQyBjb2RlYyAtIENvcHlsZWZ0IDIwMDMtMjAyMSAtIGh0dHA6Ly93d3cudmlkZW9sYW4ub3JnL3gy
NjQuaHRtbCAtIG9wdGlvbnM6IGNhYmFjPTEgcmVmPTMgZGVibG9jaz0xOjA6MCBhbmFseXNlPTB4MzoweDExMyBt
ZT1oZXggc3VibWU9NyBwc3k9MSBwc3lfcmQ9MS4wMDowLjAwIG1peGVkX3JlZj0xIG1lX3JhbmdlPTE2IGNocm9t
YV9tZT0xIHRyZWxsaXM9MSA4eDhkY3Q9MSBjcW09MCBkZWFkem9uZT0yMSwxMSBmYXN0X3Bza2lwPTEgY2hyb21h
X3FwX29mZnNldD0tMiB0aHJlYWRzPTMgbG9va2FoZWFkX3RocmVhZHM9MSBzbGljZWRfdGhyZWFkcz0wIG5yPTAg
ZGVjaW1hdGU9MSBpbnRlcmxhY2VkPTAgYmx1cmF5X2NvbXBhdD0wIGNvbnN0cmFpbmVkX2ludHJhPTAgYmZyYW1l
cz0zIGJfcHlyYW1pZD0yIGJfYWRhcHQ9MSBiX2JpYXM9MCBkaXJlY3Q9MSB3ZWlnaHRiPTEgb3Blbl9nb3A9MCB3
ZWlnaHRwPTIga2V5aW50PTI1MCBrZXlpbnRfbWluPTQgc2NlbmVjdXQ9NDAgaW50cmFfcmVmcmVzaD0wIHJjX2xv
b2thaGVhZD00MCByYz1jcmYgbWJ0cmVlPTEgY3JmPTIzLjAgcWNvbXA9MC42MCBxcG1pbj0wIHFwbWF4PTY5IHFw
c3RlcD00IGlwX3JhdGlvPTEuNDAgYXE9MToxLjAwAIAAAAAzZYiEABL//ujJ/Msp0J9Ppw5hICtpxzCPR0w6vUco
/HkPppnUBn43/tc7vePAAHUAaVrxAAAADEGaI2xBD/6qVQCAgAAAAAlBnkF4gj8AGPEAAAAJAZ5iakEPAC6g
""")
AGENT = r"""#!/usr/bin/env python3
import json
import os
import subprocess
import sys
import time
from pathlib import Path

fixture = Path(__file__).resolve().parent
quota = fixture / "agy-quota.json"
# This fixture speaks CLI stream-json. Reject the ACP probe before emitting
# any CLI events or waiting for the test to release a step.
if sys.argv[1:3] == ["acp", "--stdio"]:
    print('unknown command "acp"', file=sys.stderr)
    raise SystemExit(1)
if sys.argv[1:] == ["--version"]:
    print("agy 1.5.17")
    raise SystemExit(0)
if sys.argv[1:] == ["models"]:
    models_file = fixture / "agy-models.txt"
    if models_file.is_file():
        print(models_file.read_text(), end="")
    raise SystemExit(0)
if sys.argv[1:] == ["-p", "/usage", "--output-format", "json"] and quota.is_file():
    print(quota.read_text())
    raise SystemExit(0)
print(json.dumps({"event": "init", "conversation_id": "chrome-fixture"}), flush=True)
if any((fixture / mode).exists() for mode in (
    "coordinator-workers", "peer-mode", "federation-mode", "handoff-mode", "approval-mode", "approval-readability-mode", "approval-preview-mode", "progress-mode", "unread-forward", "project-approval-mode", "cardless-approval-ux-mode",
    "channel-silent", "choice-mode", "report-ask-mode", "publish-approval-mode", "worker-recheck-mode", "board-mode",
)):
    instruction = sys.argv[sys.argv.index("-p") + 1]
    turn_context, separator, prompt = instruction.partition("\n\n")
    assert separator and turn_context.startswith("[Terrace turn origin:")
    ctx = Path(sys.argv[sys.argv.index("--add-dir") + 1])
    config = json.loads((ctx / ".agents/plugins/project-hub/mcp_config.json").read_text())
    bridge = config["mcpServers"]["project_hub"]

    def call(tool, args):
        request = {"jsonrpc": "2.0", "id": 1, "method": "tools/call",
                   "params": {"name": tool, "arguments": args}}
        result = subprocess.check_output(
            [bridge["command"], *bridge["args"]], env=os.environ | bridge["env"],
            input=json.dumps(request) + "\n", text=True, timeout=10,
        )
        result = json.loads(result)["result"]
        if result.get("isError"):
            raise RuntimeError(result["content"][0]["text"])
        return json.loads(result["content"][0]["text"])

if (fixture / "board-mode").exists():
    change = json.loads((fixture / "board-mode").read_text())
    board = call("read_board", {})
    assert board["content"] == change["before"]
    saved = call("update_board", {"expected_version": board["version"], "content": change["after"]})
    assert saved["ok"] and saved["changed"]
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": change["reply"]}}), flush=True)
    raise SystemExit(0)

if (fixture / "channel-silent").exists():
    call("channel_no_reply", {})

if (fixture / "choice-mode").exists():
    assert bridge["env"]["TERRACE_THREAD_ROLE"] == "coordinator"
    if prompt in ("Plan the report", "Choose sections", "Another format"):
        multiple = prompt == "Choose sections"
        result = call("ask_user", {
            "question": "Which sections should I include?" if multiple else "How should I present the results?",
            "allow_multiple": multiple,
            "options": [
                {"label": "Highlights", "description": "A short overview of the week", "recommended": True},
                {"label": "Next steps", "description": "Open tasks and due dates"},
            ] if multiple else [
                {"label": "Summary", "description": "A short overview for the team", "recommended": True},
                {"label": "Table", "description": "Compare each item side by side"},
                {"label": "Detailed notes"},
            ],
        })
        assert result["status"] == "pending"
        reply = "I can tailor the report to your audience." if not multiple else "Choose the sections you need."
    elif "[Choice answer]" in prompt:
        assert "Re-check the blocker" not in prompt
        reply = "The report will use your selection."
    else:
        reply = "I will follow your latest message."
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "worker-recheck-mode").exists():
    role = bridge["env"]["TERRACE_THREAD_ROLE"]
    if role == "coordinator":
        if prompt == "Check sample connection":
            for title in ("Check connection", "Choose format"):
                call("spawn_worker_thread", {"title": title, "workspace_mode": "shared",
                                            "user_message": title, "brief": "Check the fixture."})
            reply = "Checking the sample."
        elif prompt in ("Check again", "Connection ready", "Close samples"):
            workers = call("list_worker_threads", {})["workers"]
            for w in workers:
                request = w.get("pending_request")
                if prompt == "Close samples":
                    args = {"thread_id": w["id"]}
                    if request:
                        args["dismiss_request_id"] = request["id"]
                    assert call("resolve_worker_thread", args)["status"] == "resolved"
                elif w["title"] == "Check connection":
                    args = {"thread_id": w["id"], "request_id": request["id"],
                            "user_message": prompt, "mode": "steer"}
                    assert call("message_worker_thread", args)["action"] == "started"
                    try:
                        call("message_worker_thread", args)
                    except RuntimeError:
                        pass
                    else:
                        raise AssertionError("duplicate continuation accepted")
            reply = "Samples closed." if prompt == "Close samples" else "Sent for verification."
        elif "**blocked**" in prompt:
            if "Still offline" in prompt:
                reply = "Verification failed. The sample is still offline."
            else:
                reply = "Which format?" if "Which format?" in prompt else "Connect the sample account and tell me when it is ready."
        elif "**completed**" in prompt:
            reply = "Sample verified."
        else:
            raise RuntimeError(prompt)
    else:
        if prompt.startswith("[Direct user reply to handoff "):
            assert "Text grants no permission" in prompt and "Which format?" in prompt
            reply = "Format verified."
            call("report_to_coordinator", {"status": "done", "summary": reply})
        elif prompt.startswith("[Coordinator reply to handoff "):
            assert "Coordinator assignment" in turn_context and "Re-check" in prompt
            with (fixture / "rechecks").open("a") as log:
                log.write("checked\n")
            if (fixture / "connected").is_file():
                call("report_to_coordinator", {"status": "done", "summary": "Connection verified"})
                reply = "Connected and resumed."
            else:
                reply = "Still offline. Connect the sample account until the indicator is green."
                call("report_to_coordinator", {"status": "blocked", "kind": "dependency", "summary": reply})
        else:
            question = "Choose format" in prompt
            reply = "Which format?" if question else "Connect the sample account until the indicator is green."
            result = call("report_to_coordinator", {"status": "needs_user", "owner": "user",
                          "kind": "clarification" if question else "dependency", "summary": reply})
            assert result["pending_request"]["owner"] == "coordinator"
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "coordinator-workers").exists():
    if bridge["env"]["TERRACE_THREAD_ROLE"] == "coordinator" and prompt == "Review the milestones":
        call("spawn_worker_thread", {
            "title": "Review milestones", "workspace_mode": "shared",
            "user_message": "Review the milestones", "brief": "Check the release milestones.",
        })
        reply = "I assigned the milestone review."
    else:
        reply = "Milestone review complete."
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "federation-mode").exists():
    actions = json.loads((fixture / "federation-mode").read_text())
    if "reply from remote instance" in turn_context:
        reply = actions["received"]
    elif "message from remote instance" in turn_context:
        reply = actions["incoming"]
        if "Kind: ask" in prompt:
            call("message_remote_peer", actions["answer"])
    else:
        task = actions[prompt]
        call("message_remote_peer", task["args"])
        reply = task["reply"]
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "peer-mode").exists():
    exchange = json.loads((fixture / "peer-mode").read_text())
    if "no reply requested]" in turn_context:
        reply = "Notification processed locally."
    elif "message from another project]" in turn_context:
        if bridge["env"].get("TERRACE_FORWARD_ASK") == "true" and exchange.get("forward_to"):
            call("forward_request", {"to": exchange["forward_to"], "note": exchange["note"]})
            reply = ""
        else:
            reply = exchange["reply"]
    elif "reply from another project]" in turn_context:
        reply = "We ship Friday."
    else:
        to = exchange.get("to") or next(p["id"] for p in call("list_peer_projects", {})["projects"] if p["name"] == "Release")
        call("message_coordinator", {"to": to, "message": exchange["question"], "expect_reply": not exchange.get("notify", False)})
        reply = "Checking the release date."
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "unread-forward").exists():
    if bridge["env"]["TERRACE_THREAD_ROLE"] == "coordinator":
        if prompt.startswith("Forward unread: "):
            call("message_worker_thread", {
                "thread_id": (fixture / "unread-forward").read_text(),
                "message": prompt.removeprefix("Forward unread: "),
            })
        print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": "Update received."}}), flush=True)
        raise SystemExit(0)
    deadline = time.monotonic() + 30
    while (fixture / "pause-unread-stream").exists():
        if time.monotonic() > deadline:
            raise SystemExit("Chrome test did not release the unread stream")
        time.sleep(.02)

if (fixture / "report-ask-mode").exists():
    # A worker records a status summary as its request and states the decision
    # only on its report header's last line, with look-alike lines in the body.
    role = bridge["env"]["TERRACE_THREAD_ROLE"]
    if role == "coordinator" and prompt.startswith("Spawn report ask worker: "):
        title = prompt.removeprefix("Spawn report ask worker: ")
        call("spawn_worker_thread", {
            "title": title, "workspace_mode": "shared", "user_message": title, "brief": "Check the report format.",
        })
        reply = "Spawned the worker."
    elif role == "coordinator":
        reply = "The worker is waiting for your decision."
    elif role == "worker" and "Summarize staging logs" in prompt:
        call("report_to_coordinator", {
            "status": "needs_user", "kind": "clarification",
            "summary": "Status: the staging server slows down once its memory fills up. I reproduced it three times "
                       "and the logs point at the preview cache. A restart clears it; details are in my report.",
        })
        reply = "\n".join((
            "正在核对预发布服务器的日志。",
            "日志已核对完，正在整理报告。",
            "结果 | 找到了变慢的原因；报头里的 `需用户决定` 一行是待确认的格式",
            "提交 | 无",
            "验证 | 本地复现 3 次，每次都在内存占满后变慢",
            "风险 | 重启会中断正在进行的预览",
            "需用户决定 | 预发布服务器的日志要按天还是按周汇总？（仅统计预览流量）",
            "",
            "> 需用户决定 | 旧报告里的问题：要清空缓存吗？",
            "",
            "| 字段 | 内容 |",
            "| --- | --- |",
            "| 需用户决定 | 表格里的示例行 |",
            "",
            "```text",
            "Needs from user | <one concrete decision, or None>",
            "```",
            "", "",
        )) + "\n\n".join(f"第 {n} 段：内存曲线和日志摘录的背景说明，供审阅。" for n in range(30))
    elif role == "worker" and "Review the staging table" in prompt:
        call("report_to_coordinator", {
            "status": "needs_user", "kind": "clarification",
            "summary": "May I archive the staging table?",
        })
        reply = "\n".join((
            "Field | Value",
            "--- | ---",
            "Outcome | Done",
            "Commit | None",
            "Verification | ok",
            "Risks | None",
            "Needs from user | Table ask?",
            "",
            "Outcome | Earlier",
            "Commit | None",
            "Verification | ok",
            "Risks | None",
            "Needs from user | Wrong body line?",
        ))
    elif role == "worker" and "Choose the export format" in prompt:
        call("report_to_coordinator", {
            "status": "needs_user", "kind": "clarification",
            "summary": "Should the export use JSON or Markdown? " + " ".join(
                f"Context sentence {n} explains how the downstream reader consumes the export." for n in range(12)),
        })
        reply = "Should the export use JSON or Markdown?"
    else:
        raise RuntimeError(f"Unexpected report ask turn: {role} {prompt!r}")
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "cardless-approval-ux-mode").exists():
    role = bridge["env"]["TERRACE_THREAD_ROLE"]
    if role == "coordinator" and prompt == "Spawn cardless auth worker":
        call("spawn_worker_thread", {
            "title": "Run host verification",
            "workspace_mode": "shared",
            "user_message": "Run host verification",
            "brief": "Request direct authorization before running host check.",
        })
        reply = "Spawned host verification worker."
    elif role == "coordinator" and prompt == "Spawn cardless dismiss worker":
        call("spawn_worker_thread", {
            "title": "Cleanup staging cache",
            "workspace_mode": "shared",
            "user_message": "Cleanup staging cache",
            "brief": "Request authorization before cleanup.",
        })
        reply = "Spawned staging cleanup worker."
    elif role == "coordinator" and prompt == "Spawn cardless clarification worker":
        call("spawn_worker_thread", {
            "title": "Confirm output format",
            "workspace_mode": "shared",
            "user_message": "Confirm output format",
            "brief": "Ask a clarification question.",
        })
        reply = "Spawned clarification worker."
    elif role == "coordinator" and prompt.startswith("Queue followups for "):
        target_id = prompt.removeprefix("Queue followups for ").strip()
        call("message_worker_thread", {
            "thread_id": target_id,
            "message": "Follow-up 1: verify host output",
        })
        call("message_worker_thread", {
            "thread_id": target_id,
            "message": "Follow-up 2: report final status",
        })
        reply = "Queued two coordinator follow-ups."
    elif role == "coordinator" and "**blocked**" in prompt:
        reply = "Reviewing the blocker."
    elif role == "coordinator" and "**needs_user**" in prompt:
        reply = "Worker is waiting for your decision."
    elif role == "coordinator" and "**completed**" in prompt:
        reply = "Worker finished after your decision."
    elif role == "coordinator" and "**done**" in prompt:
        reply = "Worker finished queued follow-ups."
    elif role == "worker" and "Run host verification" in prompt:
        call("report_to_coordinator", {
            "status": "needs_user",
            "kind": "authorization",
            "summary": "May I execute the host verification script against the staging service?",
        })
        reply = "May I execute the host verification script against the staging service?\n\nPlease approve or deny before I proceed."
    elif role == "worker" and "Cleanup staging cache" in prompt:
        call("report_to_coordinator", {
            "status": "needs_user",
            "kind": "authorization",
            "summary": "May I clear the staging build cache directory?",
        })
        reply = "May I clear the staging build cache directory?"
    elif role == "worker" and "Confirm output format" in prompt:
        call("report_to_coordinator", {
            "status": "needs_user",
            "kind": "clarification",
            "summary": "Should the report be formatted as JSON or Markdown?",
        })
        reply = "Should the report be formatted as JSON or Markdown?"
    elif role == "worker" and prompt.startswith("[Direct user reply to handoff ") and prompt.endswith("Keep the check paused."):
        assert "direct user message" in turn_context
        reply = "Check paused without approval."
    elif role == "worker" and "Follow-up 1: verify host output" in prompt:
        reply = "Completed queued follow-up 1."
    elif role == "worker" and "Follow-up 2: report final status" in prompt:
        reply = "Completed queued follow-up 2."
    else:
        raise RuntimeError(f"Unexpected cardless approval UX turn: {role} {prompt!r}")
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "publish-approval-mode").exists():
    role = bridge["env"]["TERRACE_THREAD_ROLE"]
    if role == "coordinator" and prompt == "Prepare release notes":
        call("spawn_worker_thread", {
            "title": "Draft release notes", "workspace_mode": "shared",
            "user_message": prompt, "brief": "Ask for review before publishing.",
        })
        reply = "I assigned the release notes."
    elif role == "worker" and "Prepare release notes" in prompt:
        call("report_to_coordinator", {
            "status": "needs_user", "kind": "review", "summary": "Review the release notes before publishing.",
        })
        reply = "The release notes are ready for review."
    elif role == "coordinator" and (prompt == "Request a synthetic publish" or
                                    ("**blocked**" in prompt and "Request kind: review" in prompt)):
        result = call("request_approval", {
            "category": "external_message", "action": "May I publish the example release notes (one message)?",
            "target": "release-notes@example.invalid", "scope": "once", "risk": "low",
        })
        assert result["status"] == "pending"
        reply = "Approval requested for the release notes."
    elif role == "coordinator" and prompt.startswith("[Authenticated Terrace approval decision]"):
        reply = "Publication cancelled." if "was denied" in prompt else "Published after the approval."
    elif role == "coordinator" and "Review the draft first." in prompt:
        reply = "Review noted."
    else:
        raise RuntimeError(f"Unexpected publish fixture turn: {role} {prompt!r}")
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "project-approval-mode").exists():
    assert bridge["env"]["TERRACE_THREAD_ROLE"] == "coordinator"
    assert prompt == "Check automatic approval"
    result = call("request_approval", {
        "category": "paid_compute", "action": "Approve fixture compute",
        "target": "fixture budget", "scope": "once", "risk": "high",
    })
    assert result["status"] == result["decision"] == "approved"
    assert result["approval"]["decision_source"] == "project_policy"
    (fixture / "policy-approved").touch()
    deadline = time.monotonic() + 15
    while not (fixture / "finish-policy-turn").exists():
        if time.monotonic() > deadline:
            raise SystemExit("Chrome test did not release the approval mode fixture")
        time.sleep(.02)
    print(json.dumps({"event": "result", "result": {
        "status": "SUCCESS", "response": "I continued in the same turn after automatic approval.",
    }}), flush=True)
    raise SystemExit(0)

if (fixture / "approval-readability-mode").exists():
    role = bridge["env"]["TERRACE_THREAD_ROLE"]
    if role == "coordinator" and prompt == "Request verbose storefront update":
        result = call("request_approval", {
            "category": "production_change",
            "action": "Remove sample-item from the demo storefront collections featured-items and seasonal-items",
            "target": " ".join([
                "Storefront demo.example.invalid: remove sample-item-0001 from catalog collection featured-items-0001",
                "and catalog collection seasonal-items-0002,",
                "keeping archived collection discontinued-items-0003 intact,",
                "verifying navigation entry nav-entry-0004 against the demo catalog,",
                "preserving catalog redirect redirect-entry-0005 for bookmarked product URLs,",
                "checking mobile and desktop copies of the sample catalog after the update,",
                "recording demo audit batch audit-batch-0006 in each of the eight test regions,",
                "and comparing each region's test inventory with the original fixture snapshot.",
            ]),
            "scope": "once",
            "risk": "high",
            "alternative": "Wait for the sample copy update to be approved, then apply it together with the collection change.",
        })
        assert result["status"] == "pending"
        reply = "Approval requested for the storefront collection update."
    elif role == "coordinator" and prompt.startswith("[Authenticated Terrace approval decision]"):
        if "was denied by the authenticated user" in prompt:
            reply = "Cache purge skipped after denial."
        else:
            reply = "Storefront collection update completed after approval."
    elif role == "coordinator" and prompt == "Request denied storefront update":
        result = call("request_approval", {
            "category": "production_change",
            "action": "Purge storefront CDN cache for all regional catalogs",
            "target": "Storefront demo.example.invalid: purge the cache for /collections/* and /products/sample-item across eight test regions",
            "scope": "once",
            "risk": "medium",
            "alternative": "Let the 15-minute cache TTL expire naturally.",
        })
        assert result["status"] == "pending"
        reply = "Approval requested for cache purge."
    else:
        raise RuntimeError(f"Unexpected approval readability fixture turn: {role} {prompt!r}")
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "approval-preview-mode").exists():
    role = bridge["env"]["TERRACE_THREAD_ROLE"]
    if role == "coordinator" and prompt == "Request previewed release email":
        result = call("request_approval", {
            "category": "external_message",
            "action": "Send external message",
            "target": "release-list@example.invalid",
            "scope": "once",
            "risk": "medium",
            "alternative": "Keep the draft in Project Notes without sending.",
            "preview": {
                "title": "Release email & config patch <img src=x onerror=window.__xss=1>",
                "fields": [
                    {"label": "Recipient", "value": "release-list@example.invalid"},
                    {"label": "Subject", "value": "v2.4.0 rollout <script>window.__xss=2</script>"},
                    {"label": "Channel", "value": "external-smtp"},
                    {"label": "Environment", "value": "staging-demo"},
                ],
                "body": "\n".join([
                    "Hello release team,",
                    "",
                    "We are preparing the v2.4.0 staged rollout for demo.example.invalid.",
                    "Literal tag test: <img src=x onerror=\"window.__xss=3\">",
                    "Literal script test: <script>window.__xss=4</script>",
                    "Key highlights:",
                    "1. Structured preview cards in approvals.",
                    "2. Automatic collapse after decision.",
                    "3. Strict textContent rendering for all fields.",
                    "4. Zero impact on legacy cards without preview.",
                    "5. Full desktop and mobile theme coverage.",
                    "Please reply with any release concerns before 18:00 UTC.",
                ]),
                "diff": "\n".join([
                    "diff --git a/deploy/config.yaml b/deploy/config.yaml",
                    "--- a/deploy/config.yaml",
                    "+++ b/deploy/config.yaml",
                    "@@ -12,6 +12,8 @@ service:",
                    "   name: demo-web",
                    "-  timeout: 5s",
                    "-  banner: legacy",
                    "+  timeout: 15s",
                    "+  banner: v2.4.0-staged-rollout-banner-with-extra-long-configuration-line-for-horizontal-scroll-check-0123456789",
                    "+  literal: <script>window.__xss=5</script>",
                    "   retries: 3",
                    "   region: demo-west-1",
                ]),
            },
        })
        assert result["status"] == "pending"
        reply = "Approval requested with structured preview."
    elif role == "coordinator" and prompt == "Request denied previewed patch":
        result = call("request_approval", {
            "category": "production_change",
            "action": "Apply staging rate-limit override",
            "target": "demo.example.invalid/limits.yaml",
            "scope": "once",
            "risk": "high",
            "preview": {
                "title": "Rate-limit patch",
                "fields": [
                    {"label": "Service", "value": "demo-gateway"},
                    {"label": "Window", "value": "15m"},
                ],
                "diff": "@@ -1,3 +1,3 @@\n-burst: 20\n+burst: 200\n steady: 10",
            },
        })
        assert result["status"] == "pending"
        reply = "Approval requested for rate-limit override."
    elif role == "coordinator" and prompt == "Request legacy no-preview approval":
        result = call("request_approval", {
            "category": "other",
            "action": "Run legacy verification script",
            "target": "scripts/verify-fixture.sh",
            "scope": "once",
            "risk": "low",
        })
        assert result["status"] == "pending"
        reply = "Legacy approval requested without preview."
    elif role == "coordinator" and prompt.startswith("[Authenticated Terrace approval decision]"):
        if "was denied by the authenticated user" in prompt:
            reply = "Rate-limit override skipped after denial."
        else:
            reply = "Approved action completed cleanly."
    else:
        raise RuntimeError(f"Unexpected approval preview fixture turn: {role} {prompt!r}")
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if (fixture / "progress-mode").exists():
    assert bridge["env"]["TERRACE_THREAD_ROLE"] == "worker"

    def wait_for(stage):
        deadline = time.monotonic() + 45
        while not (fixture / stage).exists():
            if time.monotonic() > deadline:
                raise SystemExit("Chrome test did not release the plan stage")
            time.sleep(.02)

    paragraphs = "\n\n".join(f"Worker progress paragraph {i}." for i in range(35))
    print(json.dumps({"event": "step_update", "step_update": {
        "step_type": "agent_response", "text_delta": paragraphs + "\n\n" + prompt + " is streaming.",
    }}), flush=True)
    if prompt == "Publish a tall plan":
        wait_for("publish-plan")
        steps = [
            {"id": f"step-{i}", "title": f"Step {i}", "status": "pending"} for i in range(30)
        ]
        # Leave enough content below the scroll anchor to show Jump to bottom
        # even in the taller desktop pane.
        steps[-1]["note"] = "\n".join(
            f"Verify result {i}." for i in range(1, 15)
        )
        call("update_plan", {"steps": steps})
        wait_for("grow-plan")
        call("update_plan", {"mode": "patch", "steps": [
            {"id": "step-0", "note": "\n".join(f"More detail {i}." for i in range(15))},
        ]})
        wait_for("complete-plan")
        reply = "The tall plan is ready."
    elif prompt == "Publish the plan":
        wait_for("publish-plan")
        call("update_plan", {"steps": [
            {"id": "read", "title": "Read", "status": "in_progress", "note": "Treat <tag> as text."},
            {"id": "build", "title": "Build " + "x" * 114, "status": "pending"},
            {"id": "ship", "title": "Ship", "status": "blocked"},
        ]})
        wait_for("advance-plan")
        call("update_plan", {"mode": "patch", "steps": [
            {"id": "build", "status": "in_progress"}, {"id": "read", "status": "done"},
        ]})
        reply = "Checklist published."
    else:
        assert prompt == "Continue with the plan"
        wait_for("complete-plan")
        call("update_plan", {"mode": "patch", "steps": [
            {"id": "build", "status": "done", "note": "Build verified.\nRun the final checks.\nRecord the results."},
            {"id": "ship", "status": "skipped"},
        ]})
        reply = "Checklist finished."
    print(json.dumps({"event": "step_update", "step_update": {
        "step_type": "agent_response", "text": reply,
    }}), flush=True)
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

if any((fixture / mode).exists() for mode in ("handoff-mode", "approval-mode")):
    role = bridge["env"]["TERRACE_THREAD_ROLE"]
    if role == "coordinator" and prompt == "Request an external message":
        call("spawn_worker_thread", {"title": "Send external update", "workspace_mode": "shared",
                                    "user_message": "Request an external message", "brief": "Use the approval card."})
        reply = "I asked the worker to request approval."
    elif role == "coordinator" and "**blocked**" in prompt and (fixture / "approval-mode").exists():
        assert "Send external message" in prompt and "Keep the update in this thread" in prompt
        reply = "I received the blocked request."
    elif role == "coordinator" and prompt == "Approved. Check again.":
        [worker] = call("list_worker_threads", {})["workers"]
        call("message_worker_thread", {"thread_id": worker["id"], "request_id": worker["pending_request"]["id"],
                                       "user_message": prompt})
        reply = "Checking the recorded permission."
    elif (role == "worker" and ("Request an external message" in prompt or
            prompt.startswith("[Coordinator reply to handoff "))) or (
            role == "coordinator" and prompt == "Review the request"):
        result = call("request_approval", {
            "category": "external_message", "action": "Send external message",
            "target": "release-updates-" + "long-recipient-" * 6 + "team@example.invalid",
            "scope": "once", "risk": "low",
            "alternative": "Keep the update in this thread",
        })
        if role == "worker" and prompt.endswith("Verify the saved rule."):
            assert result["status"] == "approved" and result["approval"]["decision_source"] == "project_rule"
            reply = "Verified saved permission."
        elif role == "worker":
            assert result["status"] == "blocked" and result["pending_request"]["owner"] == "coordinator"
            reply = "Waiting for review."
        else:
            assert result["status"] == "pending"
            reply = "Can I send the external message?"
    elif role == "coordinator" and prompt.startswith("[Authenticated Terrace approval decision]"):
        assert "approved" in prompt and "Granted scope: project_rule" in prompt
        [worker] = call("list_worker_threads", {})["workers"]
        call("message_worker_thread", {"thread_id": worker["id"], "request_id": worker["pending_request"]["id"],
                                       "message": "Verify the saved rule."})
        reply = "I resumed after the approval."
    elif role == "coordinator" and "**completed**" in prompt and (fixture / "approval-mode").exists():
        assert "Verified saved permission." in prompt
        [worker] = call("list_worker_threads", {})["workers"]
        assert call("resolve_worker_thread", {"thread_id": worker["id"]})["status"] == "resolved"
        reply = "Verification complete."
    elif role == "coordinator" and prompt == "Prepare our release draft":
        call("spawn_worker_thread", {
            "title": "Prepare release draft", "workspace_mode": "shared",
            "user_message": "Prepare our release draft", "brief": "Keep the internal release notes private.",
        })
        reply = "I assigned the release draft."
    elif role == "coordinator" and "**blocked**" in prompt:
        reply = "The release draft needs an audience."
    elif role == "coordinator" and "**completed**" in prompt:
        reply = "The worker kept our release draft private."
    elif role == "worker" and "Prepare our release draft" in prompt:
        assert "[Coordinator-authored context]\nKeep the internal release notes private." in prompt
        call("report_to_coordinator", {
            "status": "needs_user", "kind": "clarification", "summary": "Which audience should the release draft address?",
        })
        reply = "Which audience should the release draft address?\n\n" + "\n\n".join(
            f"Draft section {n} contains background for review." for n in range(40)
        )
    elif role == "worker" and prompt.startswith("[Direct user reply to handoff ") and prompt.endswith("Keep it private"):
        assert "direct user message" in turn_context
        reply = "I kept the release draft private."
    else:
        raise RuntimeError("Unexpected handoff fixture turn")
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

trace_steps = fixture / "trace-steps.json"
if "-p" in sys.argv and trace_steps.exists():
    for step in json.loads(trace_steps.read_text()):
        print(json.dumps({"event": "step_update", "step_update": step}), flush=True)
        time.sleep(.02)
    if (fixture / "hold-trace-completion").exists():
        deadline = time.monotonic() + 45
        while not (fixture / "complete-trace").exists():
            if time.monotonic() > deadline:
                raise SystemExit("Chrome test did not release the trace fixture")
            time.sleep(.02)
    finish_steps = fixture / "trace-finish-steps.json"
    if finish_steps.exists():
        for step in json.loads(finish_steps.read_text()):
            print(json.dumps({"event": "step_update", "step_update": step}), flush=True)
    err_file = fixture / "error.txt"
    if err_file.exists():
        print(json.dumps({"event": "error", "error": err_file.read_text()}), flush=True)
        raise SystemExit(1)
    reply = (fixture / "reply.md").read_text()
    print(json.dumps({"event": "result", "result": {"status": "SUCCESS", "response": reply}}), flush=True)
    raise SystemExit(0)

stream = fixture / "stream.md"
print(json.dumps({"event": "step_update", "step_update": {
    "step_type": "agent_response", "text_delta": stream.read_text() if stream.exists() else "Live fixture is streaming."
}}), flush=True)
deadline = time.monotonic() + 30
while not (fixture / "release").exists():
    if time.monotonic() > deadline:
        raise SystemExit("Chrome test did not release the fixture")
    time.sleep(.02)
tools = fixture / "tool-events.json"
if tools.exists():
    for step in json.loads(tools.read_text()):
        print(json.dumps({"event": "step_update", "step_update": step}), flush=True)
if (fixture / "hold-tool-completion").exists():
    deadline = time.monotonic() + 30
    while not (fixture / "complete-tools").exists():
        if time.monotonic() > deadline:
            raise SystemExit("Chrome test did not finish the tool fixture")
        time.sleep(.02)
err_file = fixture / "error.txt"
if err_file.exists():
    print(json.dumps({"event": "error", "error": err_file.read_text()}), flush=True)
    raise SystemExit(1)
reply = (fixture / "reply.md").read_text()
if (fixture / "record-argv").exists():
    (fixture / "last-argv.json").write_text(json.dumps(sys.argv[1:]))
result_payload = {"status": "SUCCESS", "response": reply}
usage_file = fixture / "usage.json"
if usage_file.exists():
    result_payload["usage"] = json.loads(usage_file.read_text())
print(json.dumps({"event": "step_update", "step_update": {
    "step_type": "agent_response", "text": reply
}}), flush=True)
print(json.dumps({"event": "result", "result": result_payload}), flush=True)
"""


def solid_png(width: int, height: int) -> bytes:
    def chunk(kind: bytes, data: bytes) -> bytes:
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

    header = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    pixels = (b"\0" + b"\x00\x80\x80" * width) * height
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) + chunk(b"IDAT", zlib.compress(pixels)) + chunk(b"IEND", b"")


def fixture_environment() -> dict[str, str]:
    return {k: v for k, v in os.environ.items() if not k.startswith((
        "TERRACE_", "AGY_PROJECTS_", "GIT_", "XDG_", "CODEX_HOME", "CLAUDE_CONFIG_DIR",
        # Pi quota discovery must stay inside the fixture, even on a configured devbox.
        "PI_CODING_AGENT_DIR", "KIMI_CODING_API_KEY", "DEEPSEEK_API_KEY",
    ))}


def stop_process(proc: subprocess.Popen) -> None:
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=6)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)


def stop_chrome(proc: subprocess.Popen) -> None:
    # Let the browser shut down its children and flush the profile first.
    stop_process(proc)
    # A launcher can exit before the browser. Wait for the rest of our private
    # process group before TemporaryDirectory removes its profile.
    try:
        for sig, timeout in ((signal.SIGTERM, 6), (signal.SIGKILL, 5)):
            os.killpg(proc.pid, sig)
            deadline = time.monotonic() + timeout
            while time.monotonic() < deadline:
                os.killpg(proc.pid, 0)
                time.sleep(.02)
    except ProcessLookupError:
        return
    raise TimeoutError(f"Chrome process group {proc.pid} survived cleanup")


class FakePushService:
    """A loopback stand-in for a Web Push service that records every message."""

    def __init__(self) -> None:
        import http.server

        self.messages: list[dict] = []
        self.status = 201
        self._cond = threading.Condition()
        service = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                with service._cond:
                    service.messages.append({"path": self.path, "headers": dict(self.headers.items()), "body": body})
                    service._cond.notify_all()
                self.send_response(service.status)
                self.send_header("Content-Length", "0")
                self.end_headers()

            def log_message(self, *args):
                pass

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.host = f"127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def endpoint(self, name: str) -> str:
        return f"http://{self.host}/push/{name}"

    def wait(self, count: int, timeout: float = 15) -> list[dict]:
        with self._cond:
            if not self._cond.wait_for(lambda: len(self.messages) >= count, timeout):
                raise AssertionError(f"push service got {len(self.messages)} messages, want {count}")
            return list(self.messages)

    def close(self) -> None:
        self.server.shutdown()
        self.server.server_close()


class FixtureSSOHandler(socketserver.StreamRequestHandler):
    """Trusted test ingress for both HTTP and WebSocket upgrades."""

    def handle(self):
        first = self.rfile.readline()
        if not first:
            return
        headers = {}
        while line := self.rfile.readline().strip():
            name, value = line.split(b":", 1)
            headers[name.lower()] = value.strip()
        upgrade = headers.get(b"upgrade", b"").lower() == b"websocket"
        if not upgrade:
            headers[b"connection"] = b"close"
        headers.update({name.encode().lower(): value.encode() for name, value in self.server.identity.items()})
        request = first + b"".join(name + b": " + value + b"\r\n" for name, value in headers.items()) + b"\r\n"
        if isinstance(self.server.backend, Path):
            upstream = socket.socket(socket.AF_UNIX)
            upstream.settimeout(5)
            upstream.connect(str(self.server.backend))
        else:
            upstream = socket.create_connection(self.server.backend, timeout=5)
        with upstream:
            upstream.sendall(request + self.rfile.read(int(headers.get(b"content-length", 0))))
            if upgrade:
                upstream.settimeout(None)
                peers = {self.connection: upstream, upstream: self.connection}
                while sources := select.select(list(peers), [], [], 30)[0]:
                    for source in sources:
                        if not (data := source.recv(65536)):
                            return
                        peers[source].sendall(data)
            else:
                while data := upstream.recv(65536):
                    self.connection.sendall(data)


@cache
def build_go_binary() -> Path:
    """Keep the build available until all Chrome test classes have run."""
    build_dir = tempfile.TemporaryDirectory(prefix="terrace-build-")
    binary = Path(build_dir.name) / "terrace"
    try:
        subprocess.run(
            ["go", "build", "-buildvcs=false", "-o", str(binary), "./cmd/terrace"],
            cwd=ROOT, env=fixture_environment(), check=True,
        )
    except BaseException:
        build_dir.cleanup()
        raise
    atexit.register(build_dir.cleanup)
    return binary


def with_sso(fn):
    """Use the trusted test ingress for user-facing approvals."""
    fn._with_sso = True
    return fn


def file_scope(scope: str):
    """Decorator to set TERRACE_FILE_SCOPE for tests exercising paths outside workspace."""
    def decorator(fn):
        fn._file_scope = scope
        return fn
    return decorator


def device_scale(scale: int):
    """Decorator to start Chrome at this real device scale factor.

    Since Chrome 159, an out-of-process iframe (such as a sandboxed preview frame)
    lays out at its CSS width times real/emulated scale when the two differ, so a
    390x844@2x emulation on a 1x headless screen gives the frame half its width.
    Tests that measure inside such a frame start Chrome at the emulated scale, as a
    real phone would be.
    """
    def decorator(fn):
        fn._device_scale = scale
        return fn
    return decorator


@unittest.skipUnless(CHROME_BIN, "Headless Chrome/Chromium binary not installed")
class GoChromeTest(unittest.IsolatedAsyncioTestCase):
    @classmethod
    def setUpClass(cls) -> None:
        if binary := os.environ.get("TERRACE_TEST_BIN"):
            cls.binary = Path(binary).resolve(strict=True)
        else:
            cls.binary = build_go_binary()

    def configure_server_environment(self) -> None:
        """Allow a test to supply fixture-specific settings before serve starts."""

    async def asyncSetUp(self) -> None:
        test_dir = tempfile.TemporaryDirectory(prefix="terrace-chrome-", dir="/tmp")
        self.addCleanup(test_dir.cleanup)
        self.root = Path(test_dir.name).resolve()
        self.scan = self.root / "workspaces"
        self.scan.mkdir()
        self.data = self.root / "data"
        fake_agent = self.root / "fake-agy"
        fake_agent.write_text(AGENT)
        fake_agent.chmod(0o700)
        self.set_reply("The Go fixture finished.")
        home = self.root / "home"
        home.mkdir()
        self.fixture_env = fixture_environment()
        self.fixture_env.update(
            HOME=str(home),
            AGY_BIN=str(fake_agent), CODEX_BIN=str(self.root / "missing-codex"),
            CLAUDE_BIN=str(self.root / "missing-claude"), PI_BIN=str(self.root / "missing-pi"),
            TERRACE_SCAN_ROOT=str(self.scan),
            GIT_CONFIG_GLOBAL=str(self.root / "gitconfig"), GIT_CONFIG_NOSYSTEM="1",
        )
        self.sso_headers = {}
        self.push_service = None
        if "_web_push" in self._testMethodName:
            self.push_service = FakePushService()
            self.addCleanup(self.push_service.close)
            self.fixture_env["TERRACE_PUSH_EXTRA_HOSTS"] = self.push_service.host
        test_fn = getattr(self, self._testMethodName, None)
        if (getattr(test_fn, "_with_sso", False) or "_approval_card" in self._testMethodName
                or "_web_push" in self._testMethodName
                or self._testMethodName in {"test_channel_discovery_binding", "test_channel_single_disable"}):
            self.fixture_env.update(TERRACE_REQUIRE_SSO="1", TERRACE_TRUSTED_PROXIES="127.0.0.1/32")
            self.sso_headers = {"X-SSO-User": "Fixture User", "X-SSO-Sub": "sso:chrome-fixture"}
        if scope := getattr(test_fn, "_file_scope", None):
            self.fixture_env["TERRACE_FILE_SCOPE"] = scope
        if mode := os.environ.get("TERRACE_TEST_DETACHED_TURNS"):
            self.fixture_env["TERRACE_DETACHED_TURNS"] = mode
        if static_dir := os.environ.get("TERRACE_TEST_STATIC_DIR"):
            self.fixture_env["TERRACE_STATIC_DIR"] = static_dir
        self.configure_server_environment()
        # Exercise the existing Unix-only bulk endpoint without requiring a second
        # OS user to run the test proxy. Go route tests cover the SSO peer identity.
        web_socket = self.root / "web.sock" if (self._testMethodName.startswith("test_channel_plan_") or self._testMethodName == "test_channel_outbound") else None
        serve_args = []
        if self._testMethodName in {"test_channel_outbound", "test_channel_source_marker", "test_channel_discovery_binding", "test_channel_owner_stale_approval",
                                    "test_channel_view_empty_history_and_updates",
                                    "test_cross_project_ask_to_channel_bound_peer", "test_front_desk_forwards_ask_to_bound_peer",
                                    "test_channel_plan_desktop", "test_channel_plan_mobile",
                                    "test_channel_single_disable", "test_channel_plan_reset_scope"}:
            token = self.root / "adapter-token"
            token.write_text("test-adapter")
            token.chmod(0o600)
            serve_args = ["--channel-uds", str(self.root / "channel.sock"), "--channel-adapter", f"mock={token}"]
        listen_args = ["--uds", str(web_socket)] if web_socket else ["--port", "0"]
        server_log = self.root / "terrace.log"
        with server_log.open("w") as log:
            self.server = subprocess.Popen(
                [str(self.binary), "serve", *listen_args, "--data-dir", str(self.data), *serve_args],
                cwd=self.root, env=self.fixture_env, stdout=log, stderr=subprocess.STDOUT,
            )
        self.addCleanup(stop_process, self.server)
        if web_socket:
            await self.wait_for_path(self.server, web_socket.exists, server_log)
        else:
            addr = await self.wait_for_path(
                self.server, lambda: re.search(r"address=(127\.0\.0\.1:\d+)", server_log.read_text()), server_log,
            )
            self.base = self.browser_base = "http://" + addr[1]
        if self.sso_headers or web_socket:
            proxy = socketserver.ThreadingTCPServer(("127.0.0.1", 0), FixtureSSOHandler)
            proxy.daemon_threads = True
            proxy.backend = web_socket or ("127.0.0.1", urlsplit(self.base).port)
            proxy.identity = self.sso_headers
            threading.Thread(target=proxy.serve_forever, daemon=True).start()
            self.addCleanup(proxy.server_close)
            self.addCleanup(proxy.shutdown)
            self.browser_base = f"http://127.0.0.1:{proxy.server_address[1]}"
            if web_socket:
                self.base = self.browser_base

        chrome_profile = self.root / "chrome"
        scale_args = [f"--force-device-scale-factor={scale}"] if (scale := getattr(test_fn, "_device_scale", None)) else []
        chrome_log = self.root / "chrome.log"
        with chrome_log.open("w") as log:
            chrome = subprocess.Popen(
                [
                    CHROME_BIN, "--headless=new", "--no-sandbox", "--disable-dev-shm-usage",
                    *getattr(self, "graphics_args", ["--disable-gpu"]),
                    "--no-first-run", "--no-proxy-server", "--remote-debugging-port=0",
                    # Size the headless OS window above all emulated desktop/mobile/tablet viewports
                    # (including 2560x1440, 820x1180@2x -> 1640x2360 and 390x844@2x -> 780x1688)
                    # so CDP input hit-testing never clips against the Ozone window bounds.
                    "--window-size=2600,2400", *scale_args,
                    # Exercise app gestures without triggering Chrome’s native history swipe.
                    "--overscroll-history-navigation=0",
                    # Headless Linux reports no pointer unless supplied. CDP touch emulation overrides this.
                    "--blink-settings=primaryPointerType=4,availablePointerTypes=4,primaryHoverType=2,availableHoverTypes=2",
                    f"--user-data-dir={chrome_profile}", "about:blank",
                ],
                cwd=self.root, env=self.fixture_env, stdout=log, stderr=log,
                start_new_session=True,
            )
        self.addCleanup(stop_chrome, chrome)
        active_port = chrome_profile / "DevToolsActivePort"
        page = await self.wait_for_path(chrome, lambda: self.chrome_page(active_port), chrome_log)
        self.cdp = CDPClient(page)
        await self.cdp.connect()
        self.addAsyncCleanup(self.cdp.close)
        self.expected_errors = collections.Counter()

    async def asyncTearDown(self) -> None:
        self.assertEqual(self.cdp.page_exceptions, [])
        self.assertEqual(self.cdp.console_errors, [])
        errors = collections.Counter(
            (status, urlsplit(url).path) for status, url in self.cdp.http_errors
        )
        self.assertEqual(errors, self.expected_errors)

    @staticmethod
    async def wait_for_path(proc, check, log=None):
        for _ in range(200):
            if result := await asyncio.to_thread(check):
                return result
            if proc.poll() is not None:
                break
            await asyncio.sleep(.05)
        diagnostic = log.read_text() if log else f"exit={proc.poll()}"
        raise AssertionError(f"Process did not start: {diagnostic}")

    def chrome_page(self, active_port):
        if not active_port.exists():
            return None
        port = active_port.read_text().partition("\n")[0]
        if not port.isdecimal():
            return None
        try:
            targets = self.request_url(f"http://127.0.0.1:{port}/json/list")
        except URLError:
            return None
        return next((t.get("webSocketDebuggerUrl") for t in targets if t["type"] == "page"), None)

    @staticmethod
    def request_url(url, method="GET", data=None, *, raw=False, headers=None):
        body = None if data is None else json.dumps(data).encode()
        request = urllib.request.Request(
            url, data=body, method=method, headers={"Content-Type": "application/json", **(headers or {})},
        )
        with HTTP.open(request, timeout=5) as response:
            if raw:
                return response.read()
            return json.load(response)

    def api(self, path, method="GET", data=None, *, raw=False):
        return self.request_url(self.base + path, method, data, raw=raw, headers=self.sso_headers)

    async def open(self, width=1440, height=900, *, mobile=False, thread=None):
        await self.cdp.set_viewport(width, height, mobile=mobile)
        url = self.browser_base + "/" + (f"#thread/{thread}" if thread else "")
        if await self.cdp.eval_js("location.href === 'about:blank'"):
            # Replace the initial about:blank entry so native right-swipe cannot navigate back to it.
            self.cdp._page_loaded.clear()
            await self.cdp.eval_js(f"window.location.replace({json.dumps(url)})")
            await asyncio.wait_for(self.cdp._page_loaded.wait(), timeout=10)
        else:
            await self.cdp.send("Page.navigate", {"url": url})
        await self.wait(f"location.origin === {json.dumps(self.browser_base)} && q('#conn-dot.ok') && q('#btn-new-project') && !q('#app').dataset.projectLoad")
        await self.cdp.eval_js("window.TerraceI18n.setLang('en')")
        if thread:
            await self.wait(f"q('#composer-wrap').checkVisibility() && location.hash === '#thread/{thread}'")

    COMPOSER_VALUE_JS = """((target) => {
        const el = typeof target === 'string' ? document.querySelector(target) : target;
        if (!el) return '';
        if (el.tagName === 'TEXTAREA' || el.tagName === 'INPUT') return el.value;
        if (!el.childNodes.length) return '';
        const blocks = new Set(['DIV', 'P', 'LI', 'BLOCKQUOTE', 'PRE', 'H1', 'H2', 'H3', 'H4', 'H5', 'H6']);
        const isBr = n => n.nodeType === 1 && n.tagName === 'BR';
        const isBlock = n => n.nodeType === 1 && blocks.has(n.tagName);
        const trailingBr = (nodes, idx) => {
            for (let i = idx + 1; i < nodes.length; i++) {
                if (isBlock(nodes[i])) return true;
                if (nodes[i].nodeType === 3 && !nodes[i].data) continue;
                return false;
            }
            return true;
        };
        let out = '', hasLine = false, prevBlock = false;
        const walk = c => {
            const nodes = c.childNodes;
            for (let i = 0; i < nodes.length; i++) {
                const n = nodes[i];
                if (n.nodeType === 3) {
                    const t = n.data.replace(/\\r\\n?/g, '\\n');
                    if (!t) continue;
                    if (prevBlock) { out += '\\n'; prevBlock = false; }
                    out += t; hasLine = true;
                } else if (isBr(n)) {
                    if (prevBlock) { out += '\\n'; prevBlock = false; }
                    hasLine = true;
                    if (!trailingBr(nodes, i)) out += '\\n';
                } else if (isBlock(n)) {
                    if (hasLine) out += '\\n';
                    prevBlock = false;
                    walk(n);
                    hasLine = true; prevBlock = true;
                } else if (n.nodeType === 1) {
                    if (prevBlock && n.childNodes.length) { out += '\\n'; prevBlock = false; }
                    walk(n);
                }
            }
        };
        walk(el);
        return out;
    })"""

    async def wait(self, predicate):
        return await self.cdp.wait_for(
            f"((q, val) => !!({predicate}))(s => document.querySelector(s), {self.COMPOSER_VALUE_JS})"
        )

    async def assert_fold_selection_is_quiet(self, selector):
        for part in ("summary", ".event-fold-body .md-body"):
            result = await self.cdp.eval_js(f"""(async () => {{
                const fold = document.querySelector({json.dumps(selector)});
                const selection = getSelection();
                const node = fold.querySelector({json.dumps(part)});
                selection.selectAllChildren(node);
                await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
                const selected = node.matches("summary") ? getComputedStyle(node).userSelect === "none"
                    : selection.toString().trim() !== "";
                const quiet = selected &&
                    !document.querySelector(".selection-toolbar") &&
                    !fold.querySelector(".event-fold-body .mark-unread-btn, .block-hover-bar");
                selection.removeAllRanges();
                return quiet;
            }})()""")
            self.assertTrue(result, f"Unexpected message actions on {selector} {part}")

    async def composer_value(self, selector="#composer-input"):
        return await self.cdp.eval_js(f"({self.COMPOSER_VALUE_JS})({json.dumps(selector)})")

    async def composer_placeholder(self, selector="#composer-input"):
        return await self.cdp.eval_js(f"document.querySelector({json.dumps(selector)})?.getAttribute('data-placeholder')")

    async def visible(self, selector):
        return await self.wait(f"q({json.dumps(selector)})?.checkVisibility()")

    async def click(self, selector, *, touch=False):
        hit_test = f"""(() => {{
            const node = document.querySelector({json.dumps(selector)});
            if (!node?.checkVisibility()) return false;
            const card = node.closest('.modal-card');
            if (card) {{
                const m = new DOMMatrix(getComputedStyle(card).transform);
                if (Math.abs(m.a - 1) > 0.001 || Math.abs(m.f) > 0.5) return false;
            }}
            node.scrollIntoView({{block: 'nearest', inline: 'nearest'}});
            const rect = node.getBoundingClientRect();
            const x = rect.x + rect.width / 2, y = rect.y + rect.height / 2;
            return node.contains(document.elementFromPoint(x, y)) && {{x, y}};
        }})()"""
        point = await self.cdp.wait_for(hit_test)
        if touch:
            await self.cdp.send("Input.dispatchTouchEvent", {"type": "touchStart", "touchPoints": [point]})
            await self.cdp.send("Input.dispatchTouchEvent", {"type": "touchEnd", "touchPoints": []})
            return
        # Hover can move a row or replace its DOM node. Hit-test the target
        # after mouseMoved before issuing the single press/release pair.
        await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", **point})
        point = await self.cdp.wait_for(hit_test)
        for kind in ("mousePressed", "mouseReleased"):
            await self.cdp.send("Input.dispatchMouseEvent", {
                "type": kind, "button": "left", "clickCount": 1, **point,
            })

    async def focus(self, selector):
        await self.visible(selector)
        await self.cdp.eval_js(f"document.querySelector({json.dumps(selector)}).focus()")

    async def choose_theme(self, pref: str, *, touch: bool = False, via_js: bool = False):
        """Pick a theme in Settings -> General, the only theme control; a dialog opened here is closed again."""
        option = f'[data-setting-theme="{pref}"]'
        applied = f"document.documentElement.dataset.themePref === {json.dumps(pref)}"
        if via_js:
            await self.cdp.eval_js(f"document.querySelector({json.dumps(option)}).click()")
            await self.wait(applied)
            return
        dialog_open = await self.cdp.eval_js("document.querySelector('#modal-terrace-settings').open")
        sidebar_open = touch and await self.cdp.eval_js("!!document.querySelector('#sidebar.open')")
        if not dialog_open:
            if touch and not sidebar_open:
                await self.open_phone_sidebar()
            await self.open_terrace_settings(touch=touch)
        await self.click(option, touch=touch)
        await self.wait(applied)
        if not dialog_open:
            await self.click("#settings-close", touch=touch)
            await self.wait("!q('#modal-terrace-settings').open")
            # Opening Settings closes the phone drawer; leave it as the caller had it.
            if sidebar_open:
                await self.open_phone_sidebar()

    async def touch(self, kind, *points, timestamp=None):
        params = {
            "type": f"touch{kind}",
            "touchPoints": [{"x": x, "y": y, "id": i} for i, (x, y) in enumerate(points)],
        }
        if timestamp is not None:
            params["timestamp"] = timestamp
        await self.cdp.send("Input.dispatchTouchEvent", params)

    async def swipe(self, *points):
        start = time.time()
        await self.touch("Start", points[0], timestamp=start)
        for step, point in enumerate(points[1:], start=1):
            await self.touch("Move", point, timestamp=start + .025 * step)
        await self.touch("End", timestamp=start + .025 * len(points))

    async def point_inside(self, selector):
        return await self.cdp.wait_for(f"""(() => {{
            const el = document.querySelector({json.dumps(selector)});
            if (!el?.checkVisibility()) return false;
            el.scrollIntoView({{block: 'center', inline: 'nearest'}});
            const rect = el.getBoundingClientRect();
            const x = Math.round(rect.x + rect.width / 2), y = Math.round(rect.y + rect.height / 2);
            return el.contains(document.elementFromPoint(x, y)) && [x, y];
        }})()""")

    async def wheel_chat(self, delta, selector="#messages-container"):
        x, y = await self.point_inside(selector)
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseMoved", "x": x, "y": y,
        })
        await self.cdp.send("Input.dispatchMouseEvent", {
            "type": "mouseWheel", "x": x, "y": y, "deltaX": 0, "deltaY": delta,
        })

    async def scroll_chat_to(self, top, selector="#messages-container"):
        box = f"document.querySelector({json.dumps(selector)})"
        current = await self.cdp.eval_js(f"{box}.scrollTop")
        if abs(current - top) <= 1:
            return current
        deadline = time.monotonic() + 10.0
        stalled_wheels = 0
        while time.monotonic() < deadline:
            start = current
            step_delta = max(-900, min(900, top - start))
            if stalled_wheels >= 2:
                x, y = await self.point_inside(selector)
                try:
                    await self.cdp.send("Input.synthesizeScrollGesture", {
                        "x": x,
                        "y": y,
                        "xDistance": 0,
                        "yDistance": -step_delta,
                        "gestureSourceType": "mouse",
                        "speed": 2400,
                    })
                except RuntimeError as exc:
                    win = await self.cdp.send("Browser.getWindowForTarget")
                    vp = await self.cdp.eval_js("({iw: innerWidth, ih: innerHeight, dpr: devicePixelRatio})")
                    raise RuntimeError(f"{exc} (point=({x}, {y}), vp={vp!r}, win={win!r})") from exc
            else:
                await self.wheel_chat(step_delta, selector)
            prev = start
            settled = 0
            step_deadline = min(deadline, time.monotonic() + 0.5)
            while time.monotonic() < step_deadline:
                await asyncio.sleep(0.05)
                current = await self.cdp.eval_js(f"{box}.scrollTop")
                if abs(current - top) <= 1:
                    return current
                if abs(current - prev) <= 0.5:
                    settled += 1
                    if settled >= 2 and (abs(current - start) > 0.5 or time.monotonic() + 0.25 >= step_deadline):
                        break
                else:
                    prev = current
                    settled = 0
            if abs(current - start) <= 0.5:
                stalled_wheels += 1
            else:
                stalled_wheels = 0
        diag = await self.cdp.eval_js(
            f"({{scrollTop: {box}?.scrollTop, hidden: document.hidden, hasFocus: document.hasFocus()}})"
        )
        raise AssertionError(f"Timed out scrolling {selector} to {top} (last={current!r}, diag={diag!r})")

    async def assert_swipe_layout(self, width, height):
        metrics = await self.cdp.eval_js("""({
            width: innerWidth, height: innerHeight,
            scrollWidth: Math.max(document.documentElement.scrollWidth, document.body.scrollWidth,
                document.getElementById('app').scrollWidth),
        })""")
        self.assertEqual((metrics["width"], metrics["height"]), (width, height))
        self.assertLessEqual(metrics["scrollWidth"], width, metrics)

    async def open_terrace_settings(self, tab="general", *, touch=False):
        await self.click("#btn-terrace-settings", touch=touch)
        await self.visible("#settings-general")
        if tab != "general":
            await self.click(f"#settings-tab-{tab}", touch=touch)
        await self.wait(f"q('#settings-tab-{tab}').ariaSelected === 'true' && q('#settings-{tab}').checkVisibility()")

    async def toggle_language(self, *, touch=False):
        sidebar_open = touch and await self.cdp.eval_js("!!document.querySelector('#sidebar.open')")
        await self.open_terrace_settings(touch=touch)
        await self.click("#btn-lang", touch=touch)
        await self.click("#settings-close", touch=touch)
        await self.wait("!q('#modal-terrace-settings').open")
        if sidebar_open:
            await self.open_phone_sidebar()

    async def open_phone_sidebar(self):
        if await self.cdp.eval_js("Boolean(document.querySelector('#btn-toggle-sidebar')?.checkVisibility())"):
            await self.click("#btn-toggle-sidebar", touch=True)
        else:
            await self.click("#btn-header-more", touch=True)
            await self.visible("#btn-worker-open-sidebar")
            await self.click("#btn-worker-open-sidebar", touch=True)
        await self.wait("q('#sidebar.open')?.getBoundingClientRect().left >= 0")

    async def open_project_page_popup(self, project_id=None, *, from_pinned=False, touch=False):
        if from_pinned:
            row = (
                f'#pinned-projects-list [data-project-id="{project_id}"]'
                if project_id
                else '#pinned-projects-list .pinned-project-row'
            )
            trigger = f"{row} .project-page-trigger"
            await self.visible(row)
            if not touch:
                await self.cdp.eval_js(f"document.querySelector({json.dumps(row)})?.scrollIntoView({{block: 'nearest'}})")
                point = await self.cdp.eval_js(f"""(() => {{
                    const r = document.querySelector({json.dumps(row)}).getBoundingClientRect();
                    return {{ x: r.x + r.width / 2, y: r.y + r.height / 2 }};
                }})()""")
                await self.cdp.send("Input.dispatchMouseEvent", {"type": "mouseMoved", **point})
            await self.visible(trigger)
            await self.click(trigger, touch=touch)
        else:
            if await self.cdp.eval_js("document.querySelector('#btn-project-switcher').getAttribute('aria-expanded') !== 'true'"):
                await self.click("#btn-project-switcher", touch=touch)
                await self.visible("#project-switcher-popover")
            row = (
                f'#project-switcher-list [data-project-id="{project_id}"]'
                if project_id
                else '#project-switcher-list .project-switcher-row:has([aria-current="true"])'
            )
            trigger = f"{row} .project-page-trigger"
            await self.visible(trigger)
            await self.click(trigger, touch=touch)
        await self.visible("#project-page")

    async def close_project_page_popup(self, *, touch=False):
        await self.click("#btn-close-project-page", touch=touch)
        await self.wait("!q('#project-page').checkVisibility()")

    async def type_text(self, text):
        await self.cdp.send("Input.insertText", {"text": text})

    async def select_all_active(self):
        await self.cdp.eval_js("""(() => {
            const el = document.activeElement;
            if (typeof el?.select === 'function') {
                el.select();
                return;
            }
            if (el?.isContentEditable) {
                const range = document.createRange();
                range.selectNodeContents(el);
                const sel = window.getSelection();
                sel.removeAllRanges();
                sel.addRange(range);
            }
        })()""")

    async def fill(self, selector, text):
        await self.focus(selector)
        await self.select_all_active()
        if text == "":
            cleared = await self.cdp.eval_js("""(() => {
                const el = document.activeElement;
                if (typeof el?.select === 'function') return false;
                if (el?.isContentEditable) {
                    if (el.childNodes.length) document.execCommand('delete');
                    return true;
                }
                return false;
            })()""")
            if not cleared:
                await self.type_text("")
        else:
            await self.type_text(text)

    async def press(self, key, key_code, modifiers=0):
        code = f"Key{key.upper()}" if len(key) == 1 else key
        down = {"type": "rawKeyDown", "key": key, "code": code, "modifiers": modifiers, "windowsVirtualKeyCode": key_code}
        if key == "Enter" and modifiers == 0:
            down["type"] = "keyDown"
            down["text"] = "\r"
            down["unmodifiedText"] = "\r"
        await self.cdp.send("Input.dispatchKeyEvent", down)
        await self.cdp.send("Input.dispatchKeyEvent", {
            "type": "keyUp", "key": key, "code": code, "modifiers": modifiers, "windowsVirtualKeyCode": key_code,
        })

    def git(self, cwd, *args):
        return subprocess.check_output(["git", *args], cwd=cwd, env=self.fixture_env, text=True)

    def new_project(self, name):
        workspace = self.scan / name.lower()
        workspace.mkdir()
        return self.api("/api/projects", "POST", {"name": name, "workspace_path": str(workspace)})

    def set_reply(self, text, *, hold=False, stream=False):
        (self.root / "error.txt").unlink(missing_ok=True)
        (self.root / "reply.md").write_text(text)
        stream_file = self.root / "stream.md"
        if stream:
            stream_file.write_text(text)
        else:
            stream_file.unlink(missing_ok=True)
        release = self.root / "release"
        if hold:
            release.unlink(missing_ok=True)
        else:
            release.touch()

    def set_error(self, text):
        (self.root / "error.txt").write_text(text)
        (self.root / "stream.md").write_text("")
        (self.root / "release").touch()

    async def forward_unread_note(self, ws, coordinator, worker, text):
        (self.root / "unread-forward").write_text(worker)
        # A worker completion can start a Coordinator report turn before the
        # next note arrives. Deliver that note as its own turn.
        self.api(f"/api/threads/{coordinator}/messages", "POST", {
            "content": f"Forward unread: {text}", "mode": "queue",
        })
        return (await self.event(ws, "message.created", lambda d: (
            d["thread_id"] == worker and d["message"]["role"] == "coordinator" and d["message"]["content"] == text
        )))["message"]

    async def mark_unread_from(self, row):
        more = json.dumps(row + " .block-more-btn")
        await self.wait(f"q({more})")
        await self.cdp.eval_js(f"""(async () => {{
            const button = document.querySelector({more});
            button.scrollIntoView({{block: 'center', behavior: 'instant'}});
            // The menu dismisses on scroll. Let the scroll event from
            // revealing the trigger run before opening the menu.
            await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        }})()""")
        await self.cdp.eval_js(f"document.querySelector({more}).click()")
        await self.click(".block-more-menu:not(.hidden) .mark-unread-btn")

    async def event(self, ws, event_type, matching=lambda data: True):
        async def receive():
            async for frame in ws:
                event = json.loads(frame)
                if event["type"] == event_type and matching(event["data"]):
                    return event["data"]
            self.fail(f"WebSocket closed before {event_type}")

        return await asyncio.wait_for(receive(), timeout=10)

    @asynccontextmanager
    async def websocket(self):
        async with websockets.connect(self.browser_base.replace("http:", "ws:") + "/ws", origin=self.browser_base) as socket:
            # Wait for the initial event-stream position before the test triggers writes.
            await self.event(socket, "ws.hello")
            yield socket

    async def switcher_order(self):
        return await self.cdp.eval_js(
            "Array.from(document.querySelectorAll('.project-switcher-row'), row => row.dataset.projectId)"
        )

    async def dirty_summary(self, pid):
        # Force revalidation in tests that exercise a held summary response.
        await self.cdp.eval_js(f"""import('./static/app/state.js').then(({{state}}) =>
            state.ws.onmessage({{data: JSON.stringify({{type: 'approval.rules.updated',
                data: {{project_id: '{pid}'}}}})}}))""")

    def seed_unread_transcript(self, tid, rows):
        start = datetime.now(timezone.utc) - timedelta(minutes=1)
        with closing(sqlite3.connect(self.data / "projects.db")) as db, db:
            db.executemany(
                "INSERT INTO messages(id, thread_id, role, content, tool_calls_json, created_at) "
                "VALUES (?, ?, ?, ?, ?, ?)",
                [(mid, tid, role, text, json.dumps(tools),
                  (start + timedelta(seconds=i)).isoformat().replace("+00:00", "Z"))
                 for i, (mid, role, text, tools) in enumerate(rows)],
            )

    async def open_long_read_conversation(self, width, height, *, mobile=False, coordinator_running_mode=None):
        created = self.new_project("Active chat")
        if coordinator_running_mode:
            self.api(f"/api/projects/{created['project']['id']}", "PATCH", {"coordinator_running_mode": coordinator_running_mode})
        tid = created["coordinator"]["id"]
        thread = f"/api/threads/{tid}"
        history = "\n\n".join(f"Earlier paragraph {i}." for i in range(55))
        self.set_reply(history)
        async with self.websocket() as ws:
            self.api(thread + "/messages", "POST", {"content": "Build a scrollback"})
            first = await self.event(ws, "message.done", lambda d: d["thread_id"] == tid)
        self.api(thread + "/read", "POST", {"message_id": first["message"]["id"]})
        await self.open(width, height, mobile=mobile, thread=tid)
        await self.wait("q('.msg-bubble')?.textContent === 'Build a scrollback'")
        return tid

    async def wheel_up_in_chat(self):
        await self.wheel_chat(-280)
        await self.visible("#btn-scroll-bottom")

    async def assert_sent_bubble_at_bottom(self):
        metrics = await self.cdp.eval_js("""new Promise(resolve => requestAnimationFrame(() =>
            requestAnimationFrame(() => {
                const box = document.querySelector('#messages-container');
                const user = [...box.querySelectorAll('.role-user')].at(-1).getBoundingClientRect();
                const viewport = box.getBoundingClientRect();
                resolve({
                    gap: box.scrollHeight - box.clientHeight - box.scrollTop,
                    wholeBubble: user.top >= viewport.top - 2 && user.bottom <= viewport.bottom + 2,
                    jumpVisible: document.querySelector('#btn-scroll-bottom').checkVisibility(),
                });
            })))""")
        self.assertEqual(metrics, {"gap": 0, "wholeBubble": True, "jumpVisible": False})
