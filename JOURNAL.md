## 2026-12-28 — Chat web search defaults

New chats inherit the selected driver's web capability when the request omits
web_search. Existing chats, including reused empty chats, keep their setting.
The API tests cover Codex, Pi and explicit opt-out. Mobile Chrome checks the
initial button state and reads back the saved setting after switching it off.

Go vet and the Chat race tests passed. The first Chrome run had one failure
in 11 tests. All 11 passed on an unchanged rerun. The cause remains unknown.
