# Contributing to Terrace

Use the Go toolchain in [go.mod](go.mod) and Git. The frontend regression suite uses Node.js 22 and Python 3.12. The live Go browser suite also needs Chrome or Chromium and the Python `websockets` package. The development browser harness runs synthetic CLI turns. It needs no provider credentials.

## Run locally

```sh
go run ./cmd/terrace serve --static-dir ./static
```

Reload the browser after changing a static asset. Build with `go build ./cmd/terrace` to exercise the embedded UI. Use a disposable `TERRACE_DATA_DIR` and an example Git workspace when testing migrations, uploads, or worktree operations.

## Regression tests and checks

Every reported bug gets a permanent automated regression test. Include the test with the fix and verify that it reproduces the bug before the fix and passes afterward. Use the live Go Chrome suite for bugs that depend on browser and server behavior together.

```sh
go vet ./...
go test -race ./...
for asset in static/*.js static/app/*.js; do node --check "$asset"; done

python3 -m unittest tests.test_api_and_frontend -v

python3 -m venv .venv
. .venv/bin/activate
python3 -m pip install 'websockets>=12.0'
python3 -m unittest discover -s tests -p 'test_go_chrome_*.py' -v
```

Set `TERRACE_TEST_CHROME` (or the legacy `AGY_TEST_CHROME` fallback) to the executable's absolute path if the browser harness cannot discover it. Set `TERRACE_TEST_BIN` to reuse an existing Go build. Otherwise the Chrome modules share one Go build per Python process. Set `TERRACE_TEST_DETACHED_TURNS=1` to exercise the detached launcher. CI starts the standalone binary outside the checkout, checks the embedded routes and MCP handshake, and runs the live Chrome suite against that same build. CI fails if Chrome is missing, any test is skipped, or a required test module has no passing tests. Maintainers can smoke-test each runtime with a test account by starting Terrace with just that CLI available, creating a project, running a small turn, and recording the CLI version, plan, chosen model, and result.

## Prepare a pull request

- Keep the change focused. Include the behavior it changes, how you verified it, and any compatibility effects. For UI changes, verify desktop and mobile layouts and keep the English and Chinese keys in sync.
- Use fictional fixtures in tests and screenshots. Review staged files and commit metadata for local paths, customer or project information, credentials, and personal identifiers. Keep transcripts and runtime state outside Git. Report vulnerabilities through [SECURITY.md](SECURITY.md).
- Record asset sources and update [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) when adding third-party code or artwork. The attachment icon in `static/index.html` uses an original inline SVG path drawn for Terrace with three nested arcs. It inherits the shared 1.75-unit icon stroke. The web UI uses system fonts and ships the KaTeX math fonts locally.
