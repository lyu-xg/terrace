# A minimal WebSocket agent

Use **Agent Bridges → Pair New Bridge**, choose **agent**, and run the generated command with an extra `--data-dir "$HOME/.terrace-echo"`. From this checkout run:

```sh
go run ./examples/byo-agent "$HOME/.terrace-echo"
```

Create a worker with that Bridge, driver `echo`, and a shared workspace. Send a message. The agent replies with the prompt length. It receives no checkout or CLI credentials.

The example uses Terrace's pinned transport, shows the wire v1 authentication transcript, and finishes after acknowledgment. It accepts one immediate job, declines controls and exits on disconnect. For long work, retain a sequenced spool, answer controls, resume only the turns the server retains and cancel outstanding MCP calls. See the [Bridge guide](../../docs/agent-bridge.md).
