# Terrace engineering journal

## 2026-12-25 · Project tasks and verified changes

I added project task dependencies, bounded repair attempts and independent review. A terminal receipt ties each worker result to a specific attempt and commit. This prevents a restart from certifying an interrupted turn solely because its transcript was closed.

The browser fixture completed a failed check, a fix, review, a peer conflict and recovery with simulated local drivers in ordinary and detached modes. Each final run recorded two writer invocations and one reviewer invocation. Neither invoked the Coordinator. A separate test exercised explicit local landing and invalidation after a new peer appeared.

I verified upgrades and reopening against a database created with the previous schema. The previous database code rejected the upgraded file. The checks use temporary repositories and synthetic drivers. They do not measure the reliability of a live reviewer.
