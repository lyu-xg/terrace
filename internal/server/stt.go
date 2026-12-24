package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const sttFile = "stt.json"

type STTConfig struct {
	Enabled   bool   `json:"enabled"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	Language  string `json:"language"`
	Prompt    string `json:"prompt"`
	APIKey    string `json:"api_key,omitempty"`
	APIKeyEnv string `json:"api_key_env"`
}

type sttState struct {
	mu     sync.Mutex
	config STTConfig
	client *http.Client
}

func (s *Server) sttRoutes(mux *http.ServeMux) {
	defaults := STTConfig{BaseURL: "https://api.openai.com/v1", Model: "gpt-4o-mini-transcribe", APIKeyEnv: "OPENAI_API_KEY"}
	c := defaults
	if data, err := os.ReadFile(filepath.Join(s.cfg.DataDir, sttFile)); err == nil && json.Unmarshal(data, &c) != nil {
		c = defaults
	}
	s.stt.config = c
	s.stt.client = newSTTClient()
	route(mux, "GET /api/settings/stt", s.sttSettings)
	route(mux, "PUT /api/settings/stt", s.sttSettings)
	route(mux, "POST /api/transcribe", s.transcribe)
}

var (
	sttLanguage = regexp.MustCompile(`^[a-zA-Z]{2,3}(?:-[a-zA-Z0-9]{2,8})?$`)
	sttEnv      = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
)

func (c STTConfig) key() (string, string) {
	// Keep control characters visible to validation, even at the ends.
	if strings.Trim(c.APIKey, " ") != "" {
		return c.APIKey, "saved"
	}
	if sttEnv.MatchString(c.APIKeyEnv) {
		if key := os.Getenv(c.APIKeyEnv); strings.Trim(key, " ") != "" {
			return key, "env"
		}
	}
	return "", "none"
}

func (c STTConfig) validate(key string) error {
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(c.BaseURL, "?#") ||
		strings.Contains(u.Host, "%") || strings.HasSuffix(u.Host, ":") {
		return badRequest("Invalid transcription base URL")
	}
	if u.Port() != "" {
		if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
			return badRequest("Invalid transcription port")
		}
	}
	host := strings.ToLower(u.Hostname())
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	ip, parseErr := netip.ParseAddr(strings.TrimSuffix(host, "."))
	if (u.Scheme != "https" && !(local && u.Scheme == "http")) || (parseErr == nil && !allowedSTTAddr(ip, false)) {
		return badRequest("Use HTTPS or a loopback transcription server")
	}
	if (c.Enabled && c.Model == "") || utf8.RuneCountInString(c.Model) > 128 || strings.IndexFunc(c.Model, unicode.IsSpace) >= 0 {
		return badRequest("Invalid transcription model")
	}
	if c.Language != "" && !sttLanguage.MatchString(c.Language) {
		return badRequest("Invalid language code")
	}
	if utf8.RuneCountInString(c.Prompt) > 1000 {
		return badRequest("Vocabulary hint is too long")
	}
	if c.APIKeyEnv != "" && !sttEnv.MatchString(c.APIKeyEnv) {
		return badRequest("Invalid API key environment variable")
	}
	if strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return badRequest("Invalid API key")
	}
	if c.Enabled && !local && strings.TrimSpace(key) == "" {
		return badRequest("An API key is required for remote transcription")
	}
	return nil
}

func (s *Server) sttSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.checkDiskAccess(r); err != nil {
		return nil, err
	}
	var update json.RawMessage
	if r.Method == http.MethodPut {
		if err := decodeBody(w, r, &update, jsonLimit, false); err != nil {
			return nil, err
		}
	}
	d := &s.stt
	d.mu.Lock()
	defer d.mu.Unlock()
	if update != nil {
		// The explicit field shadows the embedded key. Only a nonblank
		// replacement or a clear action may change the saved credential.
		req := struct {
			STTConfig
			APIKey      *string `json:"api_key"`
			ClearAPIKey bool    `json:"clear_api_key"`
		}{STTConfig: d.config}
		if err := json.Unmarshal(update, &req); err != nil {
			return nil, badRequest("Invalid voice input settings")
		}
		if req.APIKey != nil && strings.IndexFunc(*req.APIKey, unicode.IsControl) >= 0 {
			return nil, badRequest("Invalid API key")
		}
		if req.ClearAPIKey {
			req.STTConfig.APIKey = ""
		} else if req.APIKey != nil && strings.TrimSpace(*req.APIKey) != "" {
			req.STTConfig.APIKey = strings.TrimSpace(*req.APIKey)
		}
		key, _ := req.key()
		if err := req.validate(key); err != nil {
			return nil, err
		}
		if err := saveDiskJSON(s.cfg.DataDir, sttFile, req.STTConfig); err != nil {
			return nil, failure(http.StatusInternalServerError, "Cannot save voice input settings")
		}
		d.config = req.STTConfig
	}
	c := d.config
	key, source := c.key()
	return response{
		"enabled": c.Enabled, "base_url": c.BaseURL, "model": c.Model, "language": c.Language,
		"prompt": c.Prompt, "api_key_env": c.APIKeyEnv, "api_key_configured": key != "",
		"api_key_source": source, "available": c.Enabled && c.validate(key) == nil,
	}, nil
}

func (s *Server) voiceInputAvailable() bool {
	s.stt.mu.Lock()
	c := s.stt.config
	s.stt.mu.Unlock()
	key, _ := c.key()
	return c.Enabled && c.validate(key) == nil
}

func allowedSTTAddr(ip netip.Addr, loopbackOnly bool) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() ||
		(ip.Is4() && ip.As4()[0] == 0) {
		return false
	}
	// Cloud metadata addresses outside the link-local ranges.
	switch ip.WithZone("").String() {
	case "100.100.100.200", "fd00:ec2::254":
		return false
	}
	return !loopbackOnly || ip.IsLoopback()
}

func sttDialer(loopbackOnly bool) *net.Dialer {
	// Control sees each numeric destination after DNS resolution.
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	dialer.Control = func(_, address string, _ syscall.RawConn) error {
		dest, err := netip.ParseAddrPort(address)
		if err != nil || !allowedSTTAddr(dest.Addr(), loopbackOnly) {
			return errors.New("invalid transcription destination")
		}
		return nil
	}
	return dialer
}

func newSTTClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = sttDialer(false).DialContext
	local := transport.Clone()
	local.DialContext = sttDialer(true).DialContext
	transport.RegisterProtocol("http", local)
	return &http.Client{
		Transport: transport, Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

var recordingTypes = map[string]string{
	".webm": "audio/webm", ".m4a": "audio/mp4", ".mp4": "audio/mp4",
	".mp3": "audio/mpeg", ".mpeg": "audio/mpeg", ".mpga": "audio/mpeg",
	".wav": "audio/wav", ".ogg": "audio/ogg", ".flac": "audio/flac",
}

func recordingExtension(part *multipart.Part) string {
	ext := strings.ToLower(filepath.Ext(part.FileName()))
	if recordingTypes[ext] != "" {
		return ext
	}
	if ext == "" {
		kind, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		return map[string]string{
			"audio/webm": ".webm", "audio/mp4": ".m4a", "audio/x-m4a": ".m4a",
			"video/webm": ".webm", "video/mp4": ".m4a",
			"audio/mpeg": ".mp3", "audio/mp3": ".mp3", "audio/ogg": ".ogg",
			"audio/wav": ".wav", "audio/x-wav": ".wav", "audio/flac": ".flac",
		}[kind]
	}
	return ""
}

// Repackage only the audio bytes, never the caller's filename or form fields.
func transcriptionForm(r *http.Request, c STTConfig) (*bytes.Buffer, string, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, "", badRequest("Expected multipart audio")
	}
	body := new(bytes.Buffer)
	form := multipart.NewWriter(body)
	found := false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", err
		}
		if part.FormName() != "audio" {
			continue
		}
		ext := recordingExtension(part)
		if found || ext == "" {
			return nil, "", badRequest("Expected one supported audio file")
		}
		file, err := form.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="recording` + ext + `"`},
			"Content-Type":        {recordingTypes[ext]},
		})
		if err != nil {
			return nil, "", err
		}
		n, err := io.Copy(file, part)
		if err != nil {
			return nil, "", err
		}
		if n == 0 {
			return nil, "", badRequest("Empty audio")
		}
		found = true
	}
	if !found {
		return nil, "", badRequest("Missing or empty audio")
	}
	// The cap covers the entire request, including a chunked multipart epilogue.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return nil, "", err
	}
	for name, value := range map[string]string{"model": c.Model, "response_format": "json", "language": c.Language, "prompt": c.Prompt} {
		if value != "" {
			if err := form.WriteField(name, value); err != nil {
				return nil, "", err
			}
		}
	}
	return body, form.FormDataContentType(), form.Close()
}

func (s *Server) transcribe(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	s.stt.mu.Lock()
	c, client := s.stt.config, s.stt.client
	s.stt.mu.Unlock()
	key, _ := c.key()
	if !c.Enabled || c.validate(key) != nil {
		return nil, conflict("Voice input is unavailable")
	}
	key = strings.TrimSpace(key)
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if r.ContentLength > maxUploadBytes {
		return nil, &http.MaxBytesError{Limit: maxUploadBytes}
	}
	body, contentType, err := transcriptionForm(r, c)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return nil, limit
		}
		return nil, badRequest("Invalid or empty audio upload")
	}
	endpoint := strings.TrimRight(c.BaseURL, "/") + "/audio/transcriptions"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, body)
	if err != nil {
		return nil, conflict("Invalid transcription endpoint")
	}
	req.Header.Set("Content-Type", contentType)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, failure(http.StatusBadGateway, "Cannot reach transcription service")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, failure(http.StatusBadGateway, "Transcription service rejected the recording")
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit {
		return nil, failure(http.StatusBadGateway, "Cannot read transcription")
	}
	var result struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		if kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); kind != "text/plain" {
			return nil, failure(http.StatusBadGateway, "Invalid transcription response")
		}
		result.Text = string(data)
	}
	result.Text = strings.TrimSpace(result.Text)
	if key != "" && (result.Text == key || strings.Contains(result.Text, "Bearer "+key) ||
		(len(key) >= 8 && strings.Contains(result.Text, key))) {
		return nil, failure(http.StatusBadGateway, "Invalid transcription response")
	}
	if result.Text == "" {
		return nil, failure(http.StatusUnprocessableEntity, "No speech detected")
	}
	return result, nil
}
