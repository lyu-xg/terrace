package server

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
)

const sttPath = "/api/settings/stt"

func sttSetup(t *testing.T) (*fixture, map[string]string) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "sso:owner")
	t.Setenv("OPENAI_API_KEY", "")
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = "https://test.example"
	}, "")
	return f, map[string]string{"X-SSO-User": "Owner", "X-SSO-Sub": "sso:owner", "Origin": "https://test.example"}
}

func TestSTTDialControl(t *testing.T) {
	for _, local := range []bool{false, true} {
		d := sttDialer(local)
		eq(t, d.Timeout, 30*time.Second)
		eq(t, d.KeepAlive, 30*time.Second)
		for _, dest := range []string{"invalid", "localhost:80", "0.0.0.0:80", "0.1.2.3:80", "[::]:80",
			"[fe80::1%eth0]:80", "224.0.0.1:80", "[ff02::1]:80", "239.0.0.1:80",
			"169.254.169.254:80", "[::ffff:169.254.169.254]:80", "100.100.100.200:80", "[fd00:ec2::254]:80"} {
			if d.Control("tcp", dest, nil) == nil {
				t.Errorf("allowed unsafe destination %s", dest)
			}
		}
		for _, dest := range []string{"127.0.0.1:80", "[::1]:80", "[::ffff:127.0.0.1]:80"} {
			must(t, d.Control("tcp", dest, nil))
		}
		eq(t, d.Control("tcp", "192.0.2.1:443", nil) != nil, local)
	}
}

func TestSTTCorruptConfig(t *testing.T) {
	f, _ := sttSetup(t)
	s := &Server{cfg: f.cfg}
	for _, data := range []string{`{"enabled":true,`, `{"enabled":true,"base_url":"http://localhost","model":42}`} {
		must(t, os.WriteFile(filepath.Join(f.cfg.DataDir, sttFile), []byte(data), 0600))
		s.sttRoutes(http.NewServeMux())
		eq(t, s.voiceInputAvailable(), false)
		eq(t, s.stt.config.Enabled, false)
		eq(t, s.stt.config.BaseURL, "https://api.openai.com/v1")
	}
}

func TestSTTSettings(t *testing.T) {
	f, auth := sttSetup(t)
	for _, method := range []string{"GET", "PUT"} {
		f.raw(method, sttPath, nil, nil, 403)
		auth["X-SSO-Sub"] = "sso:other"
		f.raw(method, sttPath, nil, auth, 403)
		auth["X-SSO-Sub"] = "sso:owner"
	}
	settings := func(method string, data response, code int) response {
		t.Helper()
		b, err := json.Marshal(data)
		must(t, err)
		body, h := f.raw(method, sttPath, bytes.NewReader(b), auth, code)
		eq(t, h.Get("Cache-Control"), "no-store")
		if bytes.Contains(body, []byte("private-value")) || bytes.Contains(body, []byte(`"api_key"`)) {
			t.Fatal("key disclosed")
		}
		return decodeResponse[response](t, body)
	}
	flags := func(available bool) {
		t.Helper()
		for _, path := range []string{"/api/meta", "/api/config"} {
			b, _ := f.raw("GET", path, nil, auth, 200)
			eq[any](t, decodeResponse[response](t, b)["voice_input"], available)
		}
	}
	got := settings("GET", nil, 200)
	eq[any](t, got["enabled"], false)
	eq[any](t, got["model"], "gpt-4o-mini-transcribe")
	eq[any](t, got["base_url"], "https://api.openai.com/v1")
	eq[any](t, got["api_key_env"], "OPENAI_API_KEY")
	flags(false)
	for _, base := range []string{"", "ftp://localhost", "https:///path", "http://example.org", "http://127.0.0.2",
		"http://localhost.example.org", "http://localhost:65536", "https://169.254.169.254", "https://[fe80::1]", "https://[fe80::1%25eth0]",
		"https://100.100.100.200", "https://[fd00:ec2::254]", "https://[::ffff:169.254.169.254]",
		"https://user@example.org", "https://example.org/?", "https://example.org/#"} {
		settings("PUT", response{"base_url": base}, 400)
	}
	for _, data := range []response{
		{"enabled": true}, {"model": "two words"}, {"model": strings.Repeat("a", 129)},
		{"language": "zh_CN"}, {"api_key_env": "invalid"}, {"prompt": strings.Repeat("字", 1001)},
		{"enabled": true, "base_url": "http://localhost", "model": ""},
	} {
		settings("PUT", data, 400)
	}
	for _, key := range []string{"private-value\r\n", "a\tb", "a\x7fb", "a\x00b"} {
		settings("PUT", response{"api_key": key}, 400)
	}
	t.Setenv("STT_TOKEN", "private-value\n")
	settings("PUT", response{"enabled": true, "api_key_env": "STT_TOKEN"}, 400)
	got = settings("PUT", response{"enabled": true, "api_key": " private-value ", "language": "zh-CN", "prompt": strings.Repeat("字", 1000)}, 200)
	eq[any](t, got["available"], true)
	flags(true)
	for _, key := range []any{nil, "", "   "} {
		eq[any](t, settings("PUT", response{"api_key": key}, 200)["api_key_source"], "saved")
	}
	settings("PUT", response{"language": "en"}, 200)
	eq[any](t, settings("GET", nil, 200)["api_key_source"], "saved")
	info, err := os.Stat(filepath.Join(f.cfg.DataDir, sttFile))
	must(t, err)
	eq(t, info.Mode().Perm(), os.FileMode(0600))
	reloaded := &Server{cfg: f.cfg}
	reloaded.sttRoutes(http.NewServeMux())
	eq(t, reloaded.voiceInputAvailable(), true)
	if reloaded.stt.config.APIKey != "private-value" {
		t.Fatal("trimmed key did not survive reload")
	}
	settings("PUT", response{"clear_api_key": true}, 400)
	t.Setenv("STT_TOKEN", "env-private-value")
	got = settings("PUT", response{"clear_api_key": true, "api_key_env": "STT_TOKEN"}, 200)
	eq[any](t, got["api_key_source"], "env")
	eq[any](t, got["api_key_configured"], true)
	t.Setenv("STT_TOKEN", "private-value\r\n")
	flags(false)
	t.Setenv("STT_TOKEN", "")
	flags(false)
	for _, base := range []string{"http://localhost:8080", "http://[::1]:8080/v1", "http://127.0.0.1"} {
		got = settings("PUT", response{"base_url": base, "api_key_env": ""}, 200)
		eq[any](t, got["api_key_source"], "none")
		eq[any](t, got["available"], true)
	}
}

func TestTranscribe(t *testing.T) {
	f, auth := sttSetup(t)
	const path = "/api/transcribe"
	f.raw("POST", path, nil, nil, 403)
	auth["Origin"] = "https://other.example"
	f.raw("POST", path, nil, auth, 403)
	auth["Origin"] = "https://test.example"
	f.raw("POST", path, nil, auth, 409)

	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("followed cross-origin redirect")
	}))
	defer other.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/audio/transcriptions" || r.Header.Get("Authorization") != "Bearer private-value" {
			t.Error("wrong transcription request")
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		defer file.Close()
		if r.FormValue("model") != "test-model" || r.FormValue("response_format") != "json" ||
			r.FormValue("language") != "zh" || r.FormValue("prompt") != "Terrace" {
			t.Error("unexpected transcription parameters")
		}
		audio, _ := io.ReadAll(file)
		switch string(audio) {
		case "webm":
			if header.Filename != "recording.webm" || header.Header.Get("Content-Type") != "audio/webm" {
				t.Error("wrong webm filename")
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"text":"  你好 "}`)
		case "mp4":
			if header.Filename != "recording.m4a" || header.Header.Get("Content-Type") != "audio/mp4" {
				t.Error("wrong Safari filename")
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			io.WriteString(w, " hello\n")
		case "redirect":
			http.Redirect(w, r, other.URL, 307)
		case "same-origin":
			http.Redirect(w, r, "/unexpected", 302)
		case "embedded":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"text":"credential: private-value rejected"}`)
		case "large":
			io.WriteString(w, strings.Repeat("a", (2<<20)+1))
		case "echo":
			w.Header().Set("Content-Type", "text/plain")
			io.WriteString(w, r.Header.Get("Authorization"))
		case "invalid":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, "private-value")
		case "empty":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"text":" "}`)
		default:
			http.Error(w, r.Header.Get("Authorization"), 401)
		}
	}))
	defer upstream.Close()
	cfg := STTConfig{Enabled: true, BaseURL: upstream.URL + "/v1/", Model: "test-model", Language: "zh", Prompt: "Terrace", APIKey: "private-value"}
	data, err := json.Marshal(cfg)
	must(t, err)
	f.raw("PUT", sttPath, bytes.NewReader(data), auth, 200)
	upload := func(name, kind, audio string, status int) any {
		t.Helper()
		var buf bytes.Buffer
		form := multipart.NewWriter(&buf)
		part, err := form.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="audio"; filename="` + name + `"`},
			"Content-Type":        {kind},
		})
		must(t, err)
		_, err = io.WriteString(part, audio)
		must(t, err)
		must(t, form.Close())
		auth["Content-Type"] = form.FormDataContentType()
		// Hide the content length so the streaming size limit is exercised too.
		body, h := f.raw("POST", path, struct{ io.Reader }{&buf}, auth, status)
		eq(t, h.Get("Cache-Control"), "no-store")
		if bytes.Contains(body, []byte("private-value")) {
			t.Fatal("upstream secret disclosed")
		}
		return decodeResponse[response](t, body)["text"]
	}
	eq[any](t, upload("sample.webm", "audio/webm", "webm", 200), "你好")
	eq[any](t, upload("blob", "audio/webm;codecs=opus", "webm", 200), "你好")
	eq[any](t, upload("blob", "audio/mp4", "mp4", 200), "hello")
	eq[any](t, upload("blob", "video/mp4", "mp4", 200), "hello")
	eq[any](t, upload("blob", "video/webm;codecs=opus", "webm", 200), "你好")
	eq[any](t, upload("sample.m4a", "audio/mp4", "mp4", 200), "hello")
	upload("bad.txt", "audio/mp4", "mp4", 400)
	upload("blob", "text/plain", "abc", 400)
	upload("empty.wav", "audio/wav", "", 400)
	upload("clip.wav", "audio/wav", "empty", 422)
	for _, audio := range []string{"error", "redirect", "same-origin", "large", "echo", "embedded", "invalid"} {
		upload("clip.wav", "audio/wav", audio, 502)
	}
	upload("clip.wav", "audio/wav", strings.Repeat("x", maxUploadBytes), 413)
}
