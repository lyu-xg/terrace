package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
)

func TestSystemdListenerFromEnvEdgeCases(t *testing.T) {
	t.Run("unset LISTEN_PID", func(t *testing.T) {
		env := map[string]string{}
		ln, op, err := systemdListenerFromEnv(1234, func(k string) string { return env[k] }, func(k string) error { delete(env, k); return nil }, 3)
		if err != nil || op != nil || ln != nil {
			t.Fatalf("got (%v, %v, %v), want (nil, false, nil)", ln, op, err)
		}
	})

	t.Run("mismatched LISTEN_PID leaves env untouched", func(t *testing.T) {
		env := map[string]string{"LISTEN_PID": "9999", "LISTEN_FDS": "1"}
		ln, op, err := systemdListenerFromEnv(1234, func(k string) string { return env[k] }, func(k string) error { delete(env, k); return nil }, 3)
		if err != nil || op != nil || ln != nil {
			t.Fatalf("got (%v, %v, %v), want (nil, false, nil)", ln, op, err)
		}
		if env["LISTEN_PID"] != "9999" || env["LISTEN_FDS"] != "1" {
			t.Fatalf("mismatched LISTEN_PID unexpectedly cleared env: %+v", env)
		}
	})

	t.Run("zero LISTEN_FDS clears env and falls back", func(t *testing.T) {
		env := map[string]string{"LISTEN_PID": "1234", "LISTEN_FDS": "0", "LISTEN_FDNAMES": "web"}
		ln, op, err := systemdListenerFromEnv(1234, func(k string) string { return env[k] }, func(k string) error { delete(env, k); return nil }, 3)
		if err != nil || op != nil || ln != nil {
			t.Fatalf("got (%v, %v, %v), want (nil, false, nil)", ln, op, err)
		}
		if len(env) != 0 {
			t.Fatalf("expected LISTEN_* cleared, got: %+v", env)
		}
	})

	t.Run("invalid LISTEN_FDS returns error", func(t *testing.T) {
		env := map[string]string{"LISTEN_PID": "1234", "LISTEN_FDS": "not-a-number"}
		_, op, err := systemdListenerFromEnv(1234, func(k string) string { return env[k] }, func(k string) error { delete(env, k); return nil }, 3)
		if err == nil || op != nil {
			t.Fatalf("expected error for invalid LISTEN_FDS, got (%v, %v)", op, err)
		}
	})
}

// TestSystemdSocketActivationHelper acts as the socket-activated child process
// spawned by TestSystemdSocketActivationUnixAndShutdown and TestSystemdSocketActivationTCP.
func TestSystemdSocketActivationHelper(t *testing.T) {
	if os.Getenv("TERRACE_TEST_SD_HELPER") != "1" {
		return
	}
	if err := os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid())); err != nil {
		t.Fatal(err)
	}
	dataDir := os.Getenv("TERRACE_TEST_DATA_DIR")
	staticDir := os.Getenv("TERRACE_TEST_STATIC_DIR")
	args := []string{"serve", "--data-dir", dataDir}
	if staticDir != "" {
		args = append(args, "--static-dir", staticDir)
	}
	if err := run(args); err != nil {
		t.Fatalf("socket-activated serve returned error: %v", err)
	}
}

func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "t-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestSystemdSocketActivationUnixAndShutdown(t *testing.T) {
	root := shortSocketDir(t)
	sockPath := filepath.Join(root, "web.sock")
	dataDir := filepath.Join(root, "data")
	staticDir := filepath.Join(root, "static")
	if err := os.MkdirAll(staticDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte(`<link href="static/styles.css?v=1">`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "styles.css"), []byte("body{color:black}"), 0600); err != nil {
		t.Fatal(err)
	}

	parentListener, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	parentListener.SetUnlinkOnClose(false)
	defer func() {
		_ = parentListener.Close()
		_ = os.Remove(sockPath)
	}()
	beforeInfo, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	sockFile, err := parentListener.File()
	if err != nil {
		t.Fatal(err)
	}
	defer sockFile.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestSystemdSocketActivationHelper$", "-test.v")
	cmd.ExtraFiles = []*os.File{sockFile} // becomes FD 3 in child
	cmd.Env = append(os.Environ(),
		"TERRACE_TEST_SD_HELPER=1",
		"TERRACE_TEST_DATA_DIR="+dataDir,
		"TERRACE_TEST_STATIC_DIR="+staticDir,
		"LISTEN_FDS=1",
		"TERRACE_REQUIRE_SSO=0",
	)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
	})

	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
	defer client.CloseIdleConnections()

	var health map[string]any
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		res, err := client.Get("http://unix/healthz")
		if err == nil {
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode == http.StatusOK && json.Unmarshal(body, &health) == nil {
				break
			}
		}
		select {
		case <-done:
			t.Fatalf("child exited before ready: %v\n%s", exitErr, output.String())
		default:
			time.Sleep(30 * time.Millisecond)
		}
	}
	if health["status"] != "ok" {
		// Wait for os/exec to finish copying stderr before reading output.
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("socket-activated /healthz failed: %+v\n%s", health, output.String())
	}
	ver1, _ := health["static_version"].(string)
	if len(ver1) != 8 {
		t.Fatalf("unexpected static_version: %+v", health)
	}

	// Verify live static hot reload works over the socket-activated server.
	if err := os.WriteFile(filepath.Join(staticDir, "styles.css"), []byte("body{color:green}"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err := client.Get("http://unix/healthz")
	if err != nil {
		t.Fatal(err)
	}
	var health2 map[string]any
	if err := json.NewDecoder(res.Body).Decode(&health2); err != nil {
		res.Body.Close()
		t.Fatal(err)
	}
	res.Body.Close()
	if health2["static_version"] == ver1 {
		t.Fatalf("static_version did not update on live edit: %+v", health2)
	}

	// Graceful shutdown via SIGTERM must succeed without removing the inherited socket.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if exitErr != nil {
			t.Fatalf("graceful SIGTERM exit failed: %v\n%s", exitErr, output.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("timed out waiting for graceful shutdown\n%s", output.String())
	}

	afterInfo, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatalf("inherited Unix socket was removed on shutdown: %v", err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("inherited Unix socket inode changed during server lifecycle")
	}

	// Parent listener (simulating systemd socket unit) must still accept connections.
	acceptErr := make(chan error, 1)
	go func() {
		conn, err := parentListener.Accept()
		if err == nil {
			_ = conn.Close()
		}
		acceptErr <- err
	}()
	probe, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatalf("dial inherited socket after child shutdown failed: %v", err)
	}
	_ = probe.Close()
	if err := <-acceptErr; err != nil {
		t.Fatalf("parent socket accept after child shutdown failed: %v", err)
	}
}

func TestSystemdSocketActivationTCP(t *testing.T) {
	parentListener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer parentListener.Close()
	tcpFile, err := parentListener.File()
	if err != nil {
		t.Fatal(err)
	}
	defer tcpFile.Close()

	dataDir := filepath.Join(shortSocketDir(t), "data")
	cmd := exec.Command(os.Args[0], "-test.run=^TestSystemdSocketActivationHelper$", "-test.v")
	cmd.ExtraFiles = []*os.File{tcpFile} // becomes FD 3 in child
	cmd.Env = append(os.Environ(),
		"TERRACE_TEST_SD_HELPER=1",
		"TERRACE_TEST_DATA_DIR="+dataDir,
		"LISTEN_FDS=1",
		"TERRACE_REQUIRE_SSO=0",
	)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
	})

	addr := parentListener.Addr().String()
	client := &http.Client{Timeout: 2 * time.Second}
	var status int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		res, err := client.Get("http://" + addr + "/healthz")
		if err == nil {
			status = res.StatusCode
			res.Body.Close()
			if status == http.StatusOK {
				break
			}
		}
		select {
		case <-done:
			t.Fatalf("TCP socket-activated child exited early: %v\n%s", exitErr, output.String())
		default:
			time.Sleep(30 * time.Millisecond)
		}
	}
	if status != http.StatusOK {
		// Wait for os/exec to finish copying stderr before reading output.
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("TCP socket-activated /healthz status = %d\n%s", status, output.String())
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if exitErr != nil {
			t.Fatalf("TCP socket-activated graceful shutdown failed: %v\n%s", exitErr, output.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("timed out waiting for TCP child shutdown\n%s", output.String())
	}
}

func TestServeRejectsRemovedLegacyFlagAliases(t *testing.T) {
	for _, args := range [][]string{
		{"--unix-socket", "/tmp/b.sock"},
		{"--dev-static", "/tmp/b"},
		{"--hide-threads"},
	} {
		if err := serve(args); err == nil {
			t.Fatalf("expected removed legacy flag %v to fail", args)
		}
	}
}

func TestBackupDBSubcommand(t *testing.T) {
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "projects.db")
	store, err := db.Open(dbPath, filepath.Join(dataDir, "memory"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, _, err := store.CreateProject(model.Project{
		Name:          "CLI Backup Project",
		WorkspacePath: t.TempDir(),
	}); err != nil {
		t.Fatal(err)
	}

	// Explicit --out with --json while live DB is still open.
	outPath := filepath.Join(t.TempDir(), "verified-backup.db")
	var jsonBuf, errBuf bytes.Buffer
	if err := backupDB([]string{"--data-dir", dataDir, "--out", outPath, "--json"}, &jsonBuf, &errBuf); err != nil {
		t.Fatalf("backupDB --json failed: %v", err)
	}
	var summary db.BackupResult
	if err := json.Unmarshal(jsonBuf.Bytes(), &summary); err != nil {
		t.Fatalf("decode backup JSON (%q): %v", jsonBuf.String(), err)
	}
	if summary.Integrity != "ok" || summary.BackupPath != outPath || summary.SizeBytes <= 0 || summary.SchemaVersion < 17 {
		t.Fatalf("unexpected backup summary: %+v", summary)
	}

	// Default backup path under <data-dir>/backups/ and human-readable output.
	var textBuf bytes.Buffer
	errBuf.Reset()
	if err := backupDB([]string{"--data-dir", dataDir}, &textBuf, &errBuf); err != nil {
		t.Fatalf("backupDB default path failed: %v", err)
	}
	if !strings.Contains(textBuf.String(), "backup ok:") || !strings.Contains(textBuf.String(), "integrity=ok") {
		t.Fatalf("unexpected backup output: %q", textBuf.String())
	}
	backups, err := os.ReadDir(filepath.Join(dataDir, "backups"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 default backup file, got %v (%v)", backups, err)
	}

	// Flag parse errors go to stderr and leave stdout clean.
	var badOut, badErr bytes.Buffer
	if err := backupDB([]string{"--unknown-flag"}, &badOut, &badErr); err == nil {
		t.Fatal("expected unknown flag error")
	}
	if badOut.Len() != 0 || badErr.Len() == 0 {
		t.Fatalf("flag parse output went to stdout=%q stderr=%q, want stderr only", badOut.String(), badErr.String())
	}

	// Verify run() dispatches backup-db and rejects removed preflight-backup alias.
	directOut := filepath.Join(t.TempDir(), "direct.db")
	if err := run([]string{"backup-db", "--db", dbPath, "--out", directOut}); err != nil {
		t.Fatalf("backup-db failed: %v", err)
	}
	if info, err := os.Stat(directOut); err != nil || info.Size() == 0 {
		t.Fatalf("backup-db file missing or empty: %v, %v", info, err)
	}
	if err := run([]string{"preflight-backup", "--db", dbPath}); err == nil {
		t.Fatal("expected removed preflight-backup alias to fail")
	}

	// Unknown command error mentions backup-db.
	if err := run([]string{"not-a-command"}); err == nil || !strings.Contains(err.Error(), "backup-db") {
		t.Fatalf("unexpected unknown command error: %v", err)
	}
	_ = fmt.Sprintf("verified %d backup(s)", len(backups))
}

func TestNamedActivationOrder(t *testing.T) {
	if want := os.Getenv("TERRACE_TEST_ACTIVATED_OPERATOR"); want != "" {
		web, operator, err := systemdListenerFromEnv(os.Getpid(), func(key string) string {
			if key == "LISTEN_PID" {
				return strconv.Itoa(os.Getpid())
			}
			return os.Getenv(key)
		}, os.Unsetenv, 3)
		if err != nil || web == nil {
			t.Fatalf("activation: %v", err)
		}
		defer web.Close()
		if want == "legacy" {
			if operator != nil || web.Addr().String() != os.Getenv("TERRACE_TEST_WEB_PATH") {
				t.Fatal(web, operator)
			}
			return
		}
		if operator == nil {
			t.Fatal("missing operator listener")
		}
		defer operator.Close()
		if operator.Addr().String() != want || web.Addr().String() == want {
			t.Fatal(web.Addr(), operator.Addr())
		}
		return
	}
	dir := shortSocketDir(t)
	var fds []*os.File
	for _, name := range []string{"web", "operator"} {
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, name), Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		f, err := l.File()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fds = append(fds, f)
	}
	for _, names := range []string{"web:terrace-operator", "terrace-operator:web"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestNamedActivationOrder$")
		cmd.ExtraFiles = fds
		cmd.Env = append(os.Environ(), "LISTEN_FDS=2", "LISTEN_FDNAMES="+names, "TERRACE_TEST_ACTIVATED_OPERATOR="+filepath.Join(dir, "operator"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", names, err, out)
		}
		fds[0], fds[1] = fds[1], fds[0]
	}
	for _, names := range []string{"web:web", ""} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestNamedActivationOrder$")
		cmd.ExtraFiles = fds
		cmd.Env = append(os.Environ(), "LISTEN_FDS=2", "LISTEN_FDNAMES="+names, "TERRACE_TEST_ACTIVATED_OPERATOR=legacy", "TERRACE_TEST_WEB_PATH="+filepath.Join(dir, "web"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("legacy %q: %v %s", names, err, out)
		}
	}
}
