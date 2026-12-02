import hashlib
import io
import os
import platform
import stat
import subprocess
import tarfile
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


REPO_ROOT = Path(__file__).resolve().parent.parent
INSTALL_SCRIPT = REPO_ROOT / "install.sh"


def host_os_arch() -> tuple[str, str]:
    sys_name = platform.system()
    if sys_name == "Linux":
        os_name = "linux"
    elif sys_name == "Darwin":
        os_name = "darwin"
    else:
        raise AssertionError(f"Unsupported test OS: {sys_name}")

    machine = platform.machine().lower()
    if machine in ("x86_64", "amd64"):
        arch = "amd64"
    elif machine in ("aarch64", "arm64"):
        arch = "arm64"
    else:
        raise AssertionError(f"Unsupported test arch: {machine}")
    return os_name, arch


def build_release_tarball(version: str, os_name: str, arch: str) -> bytes:
    buf = io.BytesIO()
    stub = (
        "#!/bin/sh\n"
        'case "${1:-}" in\n'
        f'  version|--version) printf "terrace {version} (stub, {os_name}/{arch})\\n" ;;\n'
        '  *) printf "unexpected arg: %s\\n" "${1:-}" >&2; exit 2 ;;\n'
        "esac\n"
    ).encode("utf-8")

    with tarfile.open(fileobj=buf, mode="w:gz") as tf:
        binary_info = tarfile.TarInfo(name="terrace")
        binary_info.size = len(stub)
        binary_info.mode = 0o755
        tf.addfile(binary_info, io.BytesIO(stub))

        for doc_name in ("LICENSE", "THIRD_PARTY_NOTICES.md", "README.md", "KaTeX-LICENSE"):
            body = f"{doc_name} for {version}\n".encode("utf-8")
            info = tarfile.TarInfo(name=doc_name)
            info.size = len(body)
            info.mode = 0o644
            tf.addfile(info, io.BytesIO(body))

    return buf.getvalue()


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def build_checksums(version: str, host_archive: str, host_bytes: bytes) -> bytes:
    lines = []
    dummy_sha = "0" * 64
    for os_name in ("darwin", "linux"):
        for arch in ("amd64", "arm64"):
            name = f"terrace_{version}_{os_name}_{arch}.tar.gz"
            digest = sha256_hex(host_bytes) if name == host_archive else dummy_sha
            lines.append(f"{digest}  {name}")
    return ("\n".join(lines) + "\n").encode("utf-8")


class MockReleaseServer:
    def __init__(self, routes: dict[str, tuple[int, bytes, dict[str, str]]]):
        self.routes = routes
        self.requests: list[str] = []
        server_ref = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                server_ref.requests.append(self.path)
                entry = server_ref.routes.get(self.path)
                if entry is None:
                    self.send_response(404)
                    self.end_headers()
                    self.wfile.write(b"not found\n")
                    return
                status, body, headers = entry
                self.send_response(status)
                for key, val in headers.items():
                    self.send_header(key, val)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, format, *args):
                return

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)

    @property
    def base_url(self) -> str:
        host, port = self.httpd.server_address
        return f"http://{host}:{port}"

    def __enter__(self) -> "MockReleaseServer":
        self.thread.start()
        return self

    def __exit__(self, exc_type, exc, tb) -> None:
        self.httpd.shutdown()
        self.httpd.server_close()
        self.thread.join(timeout=5)


class TestInstallScript(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.os_name, cls.arch = host_os_arch()
        cls.v101_archive = f"terrace_v1.0.1_{cls.os_name}_{cls.arch}.tar.gz"
        cls.v101_bytes = build_release_tarball("v1.0.1", cls.os_name, cls.arch)
        cls.v101_sums = build_checksums("v1.0.1", cls.v101_archive, cls.v101_bytes)

        cls.v100_archive = f"terrace_v1.0.0_{cls.os_name}_{cls.arch}.tar.gz"
        cls.v100_bytes = build_release_tarball("v1.0.0", cls.os_name, cls.arch)
        cls.v100_sums = build_checksums("v1.0.0", cls.v100_archive, cls.v100_bytes)

    def _base_routes(self) -> dict[str, tuple[int, bytes, dict[str, str]]]:
        return {
            "/releases/latest/download/SHA256SUMS.txt": (
                302,
                b"",
                {"Location": "/releases/download/v1.0.1/SHA256SUMS.txt"},
            ),
            "/releases/download/v1.0.1/SHA256SUMS.txt": (200, self.v101_sums, {}),
            f"/releases/download/v1.0.1/{self.v101_archive}": (200, self.v101_bytes, {}),
            "/releases/download/v1.0.0/SHA256SUMS.txt": (200, self.v100_sums, {}),
            f"/releases/download/v1.0.0/{self.v100_archive}": (200, self.v100_bytes, {}),
        }

    def _run_installer(
        self,
        base_url: str,
        home_dir: Path,
        extra_env: dict[str, str] | None = None,
        path_value: str | None = None,
    ) -> subprocess.CompletedProcess[str]:
        env = {
            "HOME": str(home_dir),
            "PATH": path_value if path_value is not None else os.environ.get("PATH", "/usr/bin:/bin"),
            "TERRACE_BASE_URL": base_url,
        }
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            ["/bin/sh", str(INSTALL_SCRIPT)],
            env=env,
            capture_output=True,
            text=True,
            timeout=30,
        )

    def test_script_is_executable_and_valid_posix_sh(self) -> None:
        mode = INSTALL_SCRIPT.stat().st_mode
        self.assertTrue(mode & stat.S_IXUSR, "install.sh must have user execute bit set")
        check = subprocess.run(["/bin/sh", "-n", str(INSTALL_SCRIPT)], capture_output=True, text=True, timeout=10)
        self.assertEqual(check.returncode, 0, msg=check.stderr)

    def test_install_latest_default_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp, MockReleaseServer(self._base_routes()) as srv:
            home_dir = Path(tmp) / "home"
            home_dir.mkdir()
            res = self._run_installer(srv.base_url, home_dir)
            self.assertEqual(res.returncode, 0, msg=f"stdout={res.stdout}\nstderr={res.stderr}")

            installed = home_dir / ".local" / "bin" / "terrace"
            self.assertTrue(installed.is_file())
            self.assertEqual(stat.S_IMODE(installed.stat().st_mode) & 0o111, 0o111)

            ver = subprocess.run([str(installed), "--version"], capture_output=True, text=True, timeout=10)
            self.assertEqual(ver.returncode, 0, msg=ver.stderr)
            self.assertIn("terrace v1.0.1", ver.stdout)

            self.assertIn("Verified SHA256 checksum", res.stdout)
            self.assertIn("not currently on your PATH", res.stdout)
            self.assertIn("serve", res.stdout)
            self.assertIn("/releases/latest/download/SHA256SUMS.txt", srv.requests)
            self.assertIn(f"/releases/download/v1.0.1/{self.v101_archive}", srv.requests)
            self.assertEqual([p.name for p in installed.parent.iterdir()], ["terrace"])

    def test_install_pinned_version_with_and_without_v_prefix(self) -> None:
        for requested in ("v1.0.0", "1.0.0"):
            with self.subTest(requested=requested):
                with tempfile.TemporaryDirectory() as tmp, MockReleaseServer(self._base_routes()) as srv:
                    home_dir = Path(tmp) / "home"
                    home_dir.mkdir()
                    res = self._run_installer(
                        srv.base_url,
                        home_dir,
                        extra_env={"TERRACE_VERSION": requested},
                    )
                    self.assertEqual(res.returncode, 0, msg=f"stdout={res.stdout}\nstderr={res.stderr}")
                    installed = home_dir / ".local" / "bin" / "terrace"
                    ver = subprocess.run([str(installed), "--version"], capture_output=True, text=True, timeout=10)
                    self.assertEqual(ver.returncode, 0, msg=ver.stderr)
                    self.assertIn("terrace v1.0.0", ver.stdout)
                    self.assertNotIn("/releases/latest/download/SHA256SUMS.txt", srv.requests)

    def test_custom_install_dir_and_path_detection(self) -> None:
        with tempfile.TemporaryDirectory() as tmp, MockReleaseServer(self._base_routes()) as srv:
            home_dir = Path(tmp) / "home"
            home_dir.mkdir()
            custom_dir = Path(tmp) / "custom-bin"

            # Without custom_dir in PATH -> prints PATH hint
            res_missing = self._run_installer(
                srv.base_url,
                home_dir,
                extra_env={"TERRACE_INSTALL_DIR": str(custom_dir) + "/"},
            )
            self.assertEqual(res_missing.returncode, 0, msg=res_missing.stderr)
            installed = custom_dir / "terrace"
            self.assertTrue(installed.is_file())
            self.assertIn("not currently on your PATH", res_missing.stdout)
            self.assertIn(str(custom_dir), res_missing.stdout)

            # With custom_dir in PATH -> omits PATH warning and shows `terrace serve`
            path_with_custom = f"{custom_dir}:{os.environ.get('PATH', '/usr/bin:/bin')}"
            res_present = self._run_installer(
                srv.base_url,
                home_dir,
                extra_env={"TERRACE_INSTALL_DIR": str(custom_dir)},
                path_value=path_with_custom,
            )
            self.assertEqual(res_present.returncode, 0, msg=res_present.stderr)
            self.assertNotIn("not currently on your PATH", res_present.stdout)
            self.assertIn("terrace serve", res_present.stdout)

    def test_sha256_mismatch_aborts_without_overwriting_existing_binary(self) -> None:
        routes = self._base_routes()
        corrupted = bytearray(self.v101_bytes)
        corrupted[-1] ^= 0xFF
        routes[f"/releases/download/v1.0.1/{self.v101_archive}"] = (200, bytes(corrupted), {})

        with tempfile.TemporaryDirectory() as tmp, MockReleaseServer(routes) as srv:
            home_dir = Path(tmp) / "home"
            install_dir = Path(tmp) / "bin"
            home_dir.mkdir()
            install_dir.mkdir()
            existing = install_dir / "terrace"
            sentinel = b"#!/bin/sh\necho existing-terrace-binary\n"
            existing.write_bytes(sentinel)
            existing.chmod(0o755)

            res = self._run_installer(
                srv.base_url,
                home_dir,
                extra_env={"TERRACE_INSTALL_DIR": str(install_dir)},
            )
            self.assertNotEqual(res.returncode, 0, "Corrupted tarball must fail checksum verification")
            self.assertIn("SHA256 mismatch", res.stderr)
            self.assertEqual(existing.read_bytes(), sentinel, "Existing binary must not be overwritten")
            self.assertEqual([p.name for p in install_dir.iterdir()], ["terrace"])

    def test_rejects_invalid_version_and_missing_checksum_entry(self) -> None:
        routes = self._base_routes()
        routes["/releases/download/v1.0.1/SHA256SUMS.txt"] = (
            200,
            b"0" * 64 + b"  terrace_v1.0.1_plan9_mips.tar.gz\n",
            {},
        )
        with tempfile.TemporaryDirectory() as tmp, MockReleaseServer(routes) as srv:
            home_dir = Path(tmp) / "home"
            install_dir = Path(tmp) / "bin"
            home_dir.mkdir()
            install_dir.mkdir()

            res_missing = self._run_installer(
                srv.base_url,
                home_dir,
                extra_env={"TERRACE_INSTALL_DIR": str(install_dir)},
            )
            self.assertNotEqual(res_missing.returncode, 0)
            self.assertIn("no checksum entry", res_missing.stderr)
            self.assertFalse((install_dir / "terrace").exists())

            res_bad_ver = self._run_installer(
                srv.base_url,
                home_dir,
                extra_env={"TERRACE_INSTALL_DIR": str(install_dir), "TERRACE_VERSION": "../v1.0.0"},
            )
            self.assertNotEqual(res_bad_ver.returncode, 0)
            self.assertIn("invalid TERRACE_VERSION", res_bad_ver.stderr)


    def test_piped_stdin_execution_matches_curl_pipe_sh(self) -> None:
        script_text = INSTALL_SCRIPT.read_text(encoding="utf-8")
        with tempfile.TemporaryDirectory() as tmp, MockReleaseServer(self._base_routes()) as srv:
            home_dir = Path(tmp) / "home"
            home_dir.mkdir()
            env = {
                "HOME": str(home_dir),
                "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
                "TERRACE_BASE_URL": srv.base_url,
            }
            res = subprocess.run(
                ["/bin/sh"],
                input=script_text,
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(res.returncode, 0, msg=f"stdout={res.stdout}\nstderr={res.stderr}")
            installed = home_dir / ".local" / "bin" / "terrace"
            self.assertTrue(installed.is_file())
            ver = subprocess.run([str(installed), "--version"], capture_output=True, text=True, timeout=10)
            self.assertEqual(ver.returncode, 0, msg=ver.stderr)
            self.assertIn("terrace v1.0.1", ver.stdout)


if __name__ == "__main__":
    unittest.main()
