"""Linux integration test. Run in a disposable, private mount namespace as root."""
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
    with tempfile.TemporaryDirectory(prefix="terrace-op-", dir="/tmp") as tmp:
        root = Path(tmp)
        root.chmod(0o755)
        binary = root / "terrace"
        shutil.copy2(source, binary)
        binary.chmod(0o755)
        private = root / "operator"
        private.mkdir(mode=0o700)
        path = private / "manage.sock"
        view = root / "operator.manage.sock.inode"
        view.touch()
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
            subprocess.run(["mount", "--bind", path, view], check=True)
            try:
                subprocess.run(["mount", "-o", "remount,bind,ro", view], check=True)
                exercise(binary, listener, path, web, env)
            finally:
                subprocess.run(["umount", view], check=True)


def exercise(binary, listener, path, web, env):
    @contextlib.contextmanager
    def serve(require_sso=True):
        # Emulate PID 1's sd_listen_fds contract, including the original PID
        # across exec. The server and every child run without capabilities.
        pid = os.fork()
        if pid == 0:
            try:
                os.dup2(listener.fileno(), 3, inheritable=True)
                os.set_inheritable(3, True)
                os.setgroups([])
                os.setgid(65534)
                os.setuid(65534)
                os.execve(binary, [binary, "serve", "--uds", web, "--operator-uds", path],
                          dict(env, LISTEN_PID=str(os.getpid()), LISTEN_FDS="1",
                               LISTEN_FDNAMES="terrace-operator",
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
    path.parent.chmod(0o711)
    refused()
    path.parent.chmod(0o700)
    os.chown(path, 65534, 65534)
    refused()
    os.chown(path, 0, 0)

    def cli(*args, target=path):
        return subprocess.run([binary, "channel", *args, "--server", target],
                              env=env, text=True, capture_output=True, timeout=5)

    def wait_for_web():
        deadline = time.monotonic() + 15
        while not web.exists():
            if time.monotonic() > deadline:
                raise AssertionError("Web listener did not start")
            time.sleep(0.05)

    with serve(require_sso=False):
        wait_for_web()
        body = json.dumps({"name": "Template", "workspace_path": str(web.parent),
                           "coordinator_driver": "agy", "worker_driver": "agy"})
        raw = subprocess.check_output(["curl", "-fsS", "--unix-socket", web,
                                       "--retry", "6", "--retry-connrefused",
                                       "-H", "Content-Type: application/json", "-d", body,
                                       "http://localhost/api/projects"])
        project = json.loads(raw)["project"]["id"]

    with serve():
        wait_for_web()
        result = cli("list", "--json")
        assert result.returncode == 0, result.stderr
        assert json.loads(result.stdout)["bindings"] == []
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
        path.parent.chmod(0o711)
        path.chmod(0o666)
        try:
            for uid in (1000, 65534):
                result = subprocess.run([binary, "channel", "list", "--server", path],
                                        env=env, user=uid, group=uid, extra_groups=[],
                                        capture_output=True, timeout=5)
                assert result.returncode != 0, uid
            assert cli("list", "--json").returncode == 0
        finally:
            path.chmod(0o600)
            path.parent.chmod(0o700)


if __name__ == "__main__":
    if not __debug__:
        raise RuntimeError("run this integration test with Python assertions enabled")
    main(sys.argv[1])
