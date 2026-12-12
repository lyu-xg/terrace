package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The Finder script must find install.sh's default location as well as
// ~/bin, never a copy in the current directory or a relative PATH entry.
func TestRunnerLoginFinderScript(t *testing.T) {
	script, err := filepath.Abs("../../contrib/runner-login-codex.command")
	if err != nil {
		t.Fatal(err)
	}
	const fake = "#!/bin/sh\nprintf '%s|%s|%s\\n' \"$PWD\" \"$*\" \"$PATH\" > \"$HOME/launched\"\n"
	for _, tc := range []struct {
		name, want string
		install    []string
	}{
		{"local-bin", "", []string{".local/bin"}},
		{"home-bin", "", []string{"bin"}},
		{"same-file", "", []string{".local/bin", "link"}},
		{"both", "different copies", []string{".local/bin", "bin"}},
		{"missing", "not installed in ~/.local/bin or ~/bin", nil},
		{"not-executable", "not an executable file you own", []string{"plain"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(base, "home with space")
			for _, dir := range []string{".local/bin", "bin", "cwd"} {
				if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			// Decoys in the starting directory, the home folder and a relative PATH entry.
			for _, path := range []string{filepath.Join(base, "terrace"), filepath.Join(home, "terrace"), filepath.Join(home, "cwd", "terrace")} {
				if err := os.WriteFile(path, []byte("#!/bin/sh\ntouch \"$HOME/decoy\"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range tc.install {
				switch dir {
				case "link":
					if err := os.Symlink(filepath.Join(home, ".local/bin/terrace"), filepath.Join(home, "bin/terrace")); err != nil {
						t.Fatal(err)
					}
				case "plain":
					if err := os.WriteFile(filepath.Join(home, ".local/bin/terrace"), []byte(fake), 0600); err != nil {
						t.Fatal(err)
					}
				default:
					if err := os.WriteFile(filepath.Join(home, dir, "terrace"), []byte(fake), 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			cmd := exec.Command("/bin/sh", script)
			cmd.Dir = filepath.Join(home, "cwd")
			cmd.Env = []string{"HOME=" + home, "PATH=.:cwd:/usr/bin:/bin"}
			out, err := cmd.CombinedOutput()
			if _, e := os.Stat(filepath.Join(home, "decoy")); !os.IsNotExist(e) {
				t.Fatal("ran a decoy terrace")
			}
			if tc.want != "" {
				if err == nil || !strings.Contains(string(out), tc.want) {
					t.Fatalf("expected failure %q, got %v %q", tc.want, err, out)
				}
				if _, e := os.Stat(filepath.Join(home, "launched")); !os.IsNotExist(e) {
					t.Fatal("launched despite failure")
				}
				return
			}
			if err != nil {
				t.Fatalf("script failed: %v %q", err, out)
			}
			got := strings.TrimSpace(runnerRead(t, home, "launched"))
			want := home + "|runner login codex|" + home + "/.local/bin:" + home + "/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
			if got != want {
				t.Fatalf("launched %q, want %q", got, want)
			}
		})
	}
}
