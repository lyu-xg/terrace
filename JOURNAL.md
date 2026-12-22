# Engineering journal

## Channel steering and CLI shutdown

A follow-up in the same channel target gets a fresh request ID. Native steering checks the destination and routing permissions, then commits the earlier reply and the new delivery address together. After an interruption, the next turn uses the saved outbox record to decide whether to remind the assistant to avoid repeating its reply.

The agy driver now starts a five-second cleanup timer on an explicit terminal event. Quiet periods before that event can include legitimate background work. A finished reply with no running tools can also survive a steer that requires a restart.

Local verification covered in-process and detached delivery, CLI teardown and model retry. Vet and the Darwin arm64 build passed. Race tests passed across the driver, orchestrator, database and CLI packages in separate runs. The initial combined run hit time limits and an inherited listener conflict. Grouped tests exposed a worker completion ordering regression, corrected by limiting the new wait to Coordinators. The affected tests passed on rerun. The CLI suite passed with its original readiness deadlines in an isolated environment. These checks used local fixtures and did not exercise a live adapter.
