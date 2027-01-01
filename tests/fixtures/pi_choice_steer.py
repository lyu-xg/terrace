#!/usr/bin/env python3
"""Pi RPC fixture that opens a choice before acknowledging an in-flight steer."""

import json
import os
import subprocess
import sys
from pathlib import Path


def emit(kind, **fields):
    print(json.dumps(dict(type=kind, **fields)), flush=True)


if "--list-models" in sys.argv:
    print("fixture  model  16k  4k  no  no")
    sys.exit()

input()
input()
emit("response", id="state", command="get_state", success=True, data={"sessionId": "6844ec78-f427-4638-a339-f28e72455509"})
emit("response", id="prompt", command="prompt", success=True, data={"disposition": "started"})
emit("tool_execution_start", toolCallId="ask", toolName="ask_user", args={})
text = json.loads(input())
extension = Path(sys.argv[sys.argv.index("--extension") + 1]).read_text()
bridge, _ = json.JSONDecoder().raw_decode(extension.split('pi.registerMcpServer("project_hub", ')[1])
call = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {
    "name": "ask_user", "arguments": {"question": "Format?", "options": [{"label": "List"}, {"label": "Table"}]},
}}
output = subprocess.check_output([bridge["command"], *bridge["args"]], env=os.environ | bridge["env"],
                                 input=json.dumps(call) + "\n", text=True, timeout=5)
assert not json.loads(output)["result"].get("isError")
emit("tool_execution_end", toolCallId="ask", toolName="ask_user", result={"content": []})
emit("response", id=text["id"], command="prompt", success=True, data={"disposition": "queued"})
answer = json.loads(input())
assert "[Choice answer]" in answer["message"]
emit("response", id=answer["id"], command="prompt", success=True, data={"disposition": "queued"})
emit("message_start", message={"role": "assistant"})
emit("message_end", message={"role": "assistant", "stopReason": "stop",
                             "content": [{"type": "text", "text": "Table ready."}]})
emit("agent_settled", aborted=False)
sys.stdin.readline()
