# 2026-12-28 — Terrace Chat mode

I completed the frontend on top of the Chat backend in f79f45d. Chat reuses the main conversation pane with its own list, socket and upload routes. The project socket stays connected for attention notifications. Promotion opens the new Coordinator and keeps the original chat unless deletion is explicitly selected.

I ran the following checks serially through vif-cpu with GOMAXPROCS=2. The Chrome harness used temporary Go server instances and fixture CLIs.

| Suite | Passed in suite run | Passed on targeted rerun |
| --- | ---: | ---: |
| API and frontend | 164 | 0 |
| Chat mode | 9 | 0 |
| Transcript and scroll | 59 | 0 |
| Mermaid | 6 | 0 |
| Projects and worktrees | 62 | 2 |
| Threads and handoffs | 73 | 1 |
| Runtime and appearance | 30 | 0 |

I counted 406 distinct qualified test names across the seven logs. The project order check now filters for workspace rows because schema 55 stores the private Chat container in the same table. The disk panel and Recents tests timed out opening threads and passed on targeted reruns. I did not establish a cause for those timeouts. I isolated Pi provider settings in the harness after the development environment influenced the quota display. The Chat runtime test now delays the catalog to exercise startup with the capabilities endpoint alone.

I inspected light and dark Chrome screenshots at 1440 × 900 and 390 × 844. Firefox and live model calls were not exercised. The API exposes queue updates during a live session but omits the queue from cold chat snapshots.
