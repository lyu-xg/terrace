"""Linux integration test. Run as root with disposable sockets and data."""
import contextlib
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time


def main(source):
    with (tempfile.TemporaryDirectory(prefix="terrace-op-", dir="/tmp") as tmp,
          tempfile.TemporaryDirectory(prefix="terrace-operator-", dir="/run") as runtime):
        root = Path(tmp)
        root.chmod(0o755)
        binary = root / "terrace"
        shutil.copy2(source, binary)
        binary.chmod(0o755)
        parent = Path(runtime)
        parent.chmod(0o755)
        directory = parent / "operator"
        directory.mkdir()
        directory.chmod(0o755)
        path = directory / "manage.sock"
        state = root / "service"
        state.mkdir()
        os.chown(state, 65534, 65534)
        web = state / "web.sock"
        env = dict(os.environ, HOME=str(state), TERRACE_REQUIRE_SSO="1",
                   TERRACE_DATA_DIR=str(state / "data"), AGY_BIN="/bin/true")
        env.pop("TERRACE_SERVER", None)
        with socket.socket(socket.AF_UNIX) as listener:
            listener.bind(str(path))
            listener.listen()
            path.chmod(0o600)
            exercise(binary, listener, path, web, env)


def exercise(binary, listener, path, web, env):
    @contextlib.contextmanager
    def serve(require_sso=True, web_listener=None):
        # Emulate PID 1's sd_listen_fds contract, including the original PID
        # across exec. The server and every child run without capabilities.
        pid = os.fork()
        if pid == 0:
            try:
                os.dup2(listener.fileno(), 3, inheritable=True)
                os.set_inheritable(3, True)
                if web_listener is not None:
                    os.dup2(web_listener.fileno(), 4, inheritable=True)
                    os.set_inheritable(4, True)
                os.setgroups([])
                os.setgid(65534)
                os.setuid(65534)
                os.execve(binary, [binary, "serve", "--uds", web, "--operator-uds", path],
                          dict(env, LISTEN_PID=str(os.getpid()), LISTEN_FDS="2" if web_listener is not None else "1",
                               LISTEN_FDNAMES="terrace-operator:web" if web_listener is not None else "terrace-operator",
                               TERRACE_REQUIRE_SSO=str(int(require_sso))))
            except BaseException:
                os._exit(111)
        try:
            yield pid
        finally:
            try:
                # A privilege-refusal test may already have reaped this child.
                child, _ = os.waitpid(pid, os.WNOHANG)
                if not child:
                    os.kill(pid, signal.SIGTERM)
                    os.waitpid(pid, 0)
            except (ProcessLookupError, ChildProcessError):
                pass

    def refused():
        with serve() as pid:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                child, status = os.waitpid(pid, os.WNOHANG)
                if child:
                    assert os.waitstatus_to_exitcode(status) == 1, status
                    return
                time.sleep(0.05)
            raise AssertionError("server started with unsafe operator metadata")

    path.chmod(0o666)
    refused()
    path.chmod(0o600)
    path.parent.chmod(0o775)
    refused()
    path.parent.chmod(0o755)
    path.parent.parent.chmod(0o1777)
    refused()
    path.parent.parent.chmod(0o755)
    os.chown(path.parent, 65534, 65534)
    refused()
    os.chown(path.parent, 0, 0)
    os.chown(path, 65534, 65534)
    refused()
    os.chown(path, 0, 0)

    saved = path.with_name("original.sock")
    path.rename(saved)
    path.symlink_to(saved)
    try:
        refused()
    finally:
        path.unlink()
        saved.rename(path)

    def cli(*args, target=path, timeout=5):
        return subprocess.run([binary, "channel", *args, "--server", target],
                              env=env, text=True, capture_output=True, timeout=timeout)

    def wait_for_inventory(pid):
        deadline = time.monotonic() + 15
        last_error = "no response"
        while (remaining := deadline - time.monotonic()) > 0:
            child, status = os.waitpid(pid, os.WNOHANG)
            if child:
                raise AssertionError(f"service exited with {os.waitstatus_to_exitcode(status)}")
            try:
                result = cli("list", "--json", timeout=min(1.0, remaining))
            except subprocess.TimeoutExpired:
                continue
            if result.returncode == 0:
                return json.loads(result.stdout)
            last_error = result.stderr
            time.sleep(0.05)
        raise AssertionError(f"operator listener did not become ready: {last_error}")

    with serve(require_sso=False) as pid:
        wait_for_inventory(pid)
        body = json.dumps({"name": "Template", "workspace_path": str(web.parent),
                           "coordinator_driver": "agy", "worker_driver": "agy"})
        raw = subprocess.check_output(["curl", "-fsS", "--unix-socket", web,
                                       "--retry", "6", "--retry-connrefused",
                                       "-H", "Content-Type: application/json", "-d", body,
                                       "http://localhost/api/projects"])
        project = json.loads(raw)["project"]["id"]

    # Pass both listeners, as in a service with an existing Web socket unit.
    with contextlib.ExitStack() as stack:
        web_listener = stack.enter_context(socket.socket(socket.AF_UNIX))
        web_listener.bind(str(web))
        web_listener.listen()
        web.chmod(0o660)
        pid = stack.enter_context(serve(web_listener=web_listener))
        assert wait_for_inventory(pid)["bindings"] == []
        resolve = [binary, "ops", "resolve-done", "--json", "--project", project,
                   "--older-than", "7d", "--operator-uds", path]
        preview = json.loads(subprocess.check_output(resolve, env=env, timeout=5))
        assert preview["dry_run"] and preview["workers"] == []
        applied = json.loads(subprocess.check_output(resolve + ["--apply"], env=env, timeout=5))
        assert not applied["dry_run"] and applied["resolved"] == 0
        retention = [binary, "ops", "retention", "--operator-uds", path, "--json"]
        report = subprocess.run(retention, env=env, check=True, capture_output=True, timeout=15)
        assert json.loads(report.stdout)["dry_run"]
        vacuum = subprocess.run([*retention, "--apply", "--vacuum"], env=env, check=True,
                                capture_output=True, timeout=20)
        assert json.loads(vacuum.stdout)["vacuumed"]
        assert cli("list", "--json", target=web).returncode != 0
        result = cli("autobind", "show", "--adapter", "fixture")
        assert result.returncode == 0 and json.loads(result.stdout) is None
        result = cli("autobind", "set", "--adapter", "fixture", "--template-project",
                     project, "--tenant-keys", "tenant", "--owners", "owner")
        assert result.returncode == 0, result.stderr
        assert json.loads(cli("autobind", "show", "--adapter", "fixture").stdout)["owner_ids"] == ["owner"]
        assert cli("autobind", "disable", "--adapter", "fixture").returncode == 0
        result = cli("bind", "--project", project, "--adapter", "fixture",
                     "--conversation", "room", "--kind", "group")
        assert result.returncode == 0, result.stderr
        binding = result.stdout.strip()
        assert cli("configure", "--project", project, "--binding", binding,
                   "--owner-ids", "owner").returncode == 0
        assert cli("disable", "--project", project, "--binding", binding).returncode == 0
        plan = path.parent / "plan.json"
        plan.write_text(json.dumps({"bindings": [{"project_id": project,
                        "adapter_id": "fixture", "conversation_id": "planned",
                        "conversation_kind": "direct"}]}))
        assert cli("apply", "-f", plan, "--dry-run").returncode == 0
        assert cli("apply", "-f", plan).returncode == 0
        # Test non-root peers even when a client can traverse the directory
        # and connect. The kernel credential check must still close the stream.
        path.chmod(0o666)
        try:
            for uid in (1000, 65534):
                denied = subprocess.run(retention, env=env, user=uid, group=uid, extra_groups=[],
                                        capture_output=True, timeout=5)
                assert denied.returncode != 0, uid
                result = subprocess.run([binary, "channel", "list", "--server", path],
                                        env=env, user=uid, group=uid, extra_groups=[],
                                        capture_output=True, timeout=5)
                assert result.returncode != 0, uid
                denied = subprocess.run(resolve + ["--apply"], env=env, user=uid, group=uid,
                                        extra_groups=[], capture_output=True, timeout=5)
                assert denied.returncode != 0, uid
            assert cli("list", "--json").returncode == 0
        finally:
            path.chmod(0o600)


if __name__ == "__main__":
    if not __debug__:
        raise RuntimeError("run this integration test with Python assertions enabled")
    main(sys.argv[1])
