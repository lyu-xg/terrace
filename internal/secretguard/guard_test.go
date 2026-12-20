package secretguard

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

const guardEnv = "TERRACE_CHANNEL_SECRET_GUARD"

func TestCredentialShapes(t *testing.T) {
	long := strings.Repeat("a", 36)
	header := "-----BEGIN " + "RSA PRIVATE KEY-----"
	encrypted := header + "\r\nProc-Type: 4,ENCRYPTED\r\nDEK-Info: DEMO," + strings.Repeat("0", 16)
	cases := []struct{ kind, prefix, secret, suffix string }{
		{"private_key", "", "-----BEGIN " + "RSA PRIVATE KEY-----\n" + long + "\n" + long + "\n-----END RSA PRIVATE KEY-----", "\nnext line"},
		{"private_key", "", "-----BEGIN " + "PRIVATE KEY-----\r\n" + long + "\r\n" + long, ""},
		{"private_key", "", encrypted + "\r\n\r\n" + long + "\r\n" + long + "==", "\r\nNext steps follow."},
		{"private_key", "", encrypted + "\r\n" + long + "\r\n" + long, ""},
		{"private_key", "", header, "\nThis line is ordinary prose."},
		{"openai", "", "sk-proj-" + long + "-a_1", ""},
		{"openai", "", "sk-svcacct-" + long + "-a_1", ""},
		{"openai", "", "sk-admin-" + long + "-a_1", ""},
		{"openai", "", "sk-" + long[:20], ""},
		{"anthropic", "", "sk-ant-" + long + "_a-1", ""},
		{"aws", "", "AKIA" + strings.Repeat("A", 16), ""},
		{"aws", "", "ASIA" + strings.Repeat("0", 16), ""},
		{"google", "", "AIza" + long[:33] + "_-", ""},
		{"stripe", "", "sk_live_" + long, ""},
		{"stripe", "", "rk_live_" + long, ""},
		{"bearer", "Authorization: Bearer ", "fake.abc==", ""},
		{"bearer", "authorization: bearer ", "ghp_" + long, ""},
		{"bearer", "Bearer ", long + "~+", ""},
		{"bearer", "Bearer ", "eyJ" + long + "." + long + "." + long, ""},
		{"bearer", "bearer ", "Demo9_" + long, ""},
		{"bearer", "Authorization: Bearer ", "abc.abc.abc", ""},
		{"bearer", "Authorization: Bearer ", "authentication_header", ""},
		{"url_password", "https://demo:", "ghp_" + long + ":extra", "@example.invalid/a?b=c"},
		{"url_password", "http://demo:", "abcdefgh", "@example.invalid"},
	}
	for _, p := range []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xoxb-", "xoxa-", "xoxp-", "xoxr-", "xoxs-"} {
		kind := "github"
		if strings.HasPrefix(p, "xox") {
			kind = "slack"
		}
		cases = append(cases, struct{ kind, prefix, secret, suffix string }{kind, "", p + long, ""})
	}
	for _, mode := range []string{"", "redact", "block", "off", "invalid"} {
		t.Setenv(guardEnv, mode)
		for i, tc := range cases {
			in := tc.prefix + tc.secret + tc.suffix
			want := tc.prefix + "[REDACTED:" + tc.kind + "]" + tc.suffix
			var wantErr error
			switch mode {
			case "off":
				want = in
			case "block":
				want, wantErr = "", model.ErrChannelSecretBlocked
			}
			if got, err := Outbound(in); got != want || !errors.Is(err, wantErr) {
				t.Errorf("mode %q case %d (%s) unexpected content or error %v", mode, i, tc.kind, err)
			}
		}
	}
}

func TestOrdinaryText(t *testing.T) {
	t.Setenv(guardEnv, "block")
	sha := strings.Repeat("abcdef01", 5)
	text := "git show " + sha + " /tmp/docs/skill.md https://docs.example.invalid/path@host Bearer token\n" +
		"const prefix = \"sk-proj-\"; let x = 'xoxb-demo'; task-" + sha + "; authorization: basic short\n"
	for _, prefix := range []string{"thr", "proj", "req", "bind", "out", "msg", "om", "omt", "ou", "oc", "flink"} {
		text += prefix + "_" + sha + " " + prefix + "_ghp_" + sha + " "
	}
	if got, err := Outbound(text); err != nil || got != text {
		t.Fatal("ordinary text changed", err)
	}
}

func TestNonCredentialURLsAndBearerProse(t *testing.T) {
	t.Setenv(guardEnv, "block")
	for _, text := range []string{
		"https://example.com:8443?email=alice@example.com",
		"https://example.com:8443#notify=ops@example.com",
		"check bearer internal/server/auth.go",
		"bearer authentication_header",
		"bearer v1.2.3",
		"bearer api.example.com",
		"bearer longInternalDirectory123/auth.go",
		"bearer authentication.example.com",
	} {
		if got, err := Outbound(text); err != nil || got != text {
			t.Errorf("ordinary text was blocked or changed: %q", text)
		}
	}
}

func TestSafeCounts(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	secret := "ghp_" + strings.Repeat("z", 36)
	in := secret + " and " + secret
	for _, mode := range []string{"redact", "block", "off"} {
		buf.Reset()
		t.Setenv(guardEnv, mode)
		got, err := Outbound(in)
		if mode == "off" {
			if buf.Len() != 0 || got != in || err != nil {
				t.Fatal("off changed content or logged")
			}
			continue
		}
		if strings.Contains(buf.String(), secret) || !strings.Contains(buf.String(), `"github":2`) || strings.Contains(got, secret) {
			t.Fatal("unsafe output or incorrect counts")
		}
	}
}
