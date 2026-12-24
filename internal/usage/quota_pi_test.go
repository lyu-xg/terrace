package usage

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Existing snapshot tests must never send an ambient API key to a live service.
func TestMain(m *testing.M) {
	os.Unsetenv("KIMI_CODING_API_KEY")
	os.Unsetenv("DEEPSEEK_API_KEY")
	m.Run()
}

func TestPiWhitespaceKeysAreUnconfigured(t *testing.T) {
	t.Setenv("KIMI_CODING_API_KEY", " \t\n")
	t.Setenv("DEEPSEEK_API_KEY", "\r\n ")
	if kimi, deepSeek := configuredPiProviders(t.TempDir()); kimi || deepSeek {
		t.Errorf("whitespace keys enabled providers: kimi=%t deepseek=%t", kimi, deepSeek)
	}
}

func TestPiOtherProvidersNeverProbe(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "pi")
	calls := filepath.Join(dir, "called")
	fixtureFile(t, bin, fmt.Sprintf("#!/bin/sh\ntouch %q\n", calls), 0700)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unexpected HTTP request")
	}))
	defer srv.Close()
	reader := NewQuotaReader(QuotaOptions{PiBin: bin, PiAgentDir: dir, KimiUsageURL: srv.URL})
	for _, auth := range []string{"", `{"openrouter":{"type":"oauth"}}`, `{"kimi-coding":{}}`, `{"kimi-coding":""}`, `{"kimi-coding":null,"deepseek":{}}`} {
		fixtureFile(t, filepath.Join(dir, "settings.json"), `{"defaultProvider":"openrouter"}`, 0600)
		fixtureFile(t, filepath.Join(dir, "auth.json"), auth, 0600)
		for _, refresh := range []bool{false, true} {
			q := reader.Snapshots(t.Context(), refresh)[2]
			checkQuota(t, q, "pi", "unavailable", "multi_provider")
			if q.Refreshing || q.Note == "" {
				t.Fatal("expected the per-provider note")
			}
		}
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("unexpected Pi invocation")
	}
}

const kimiFixture = `{
	"usage":{"limit":"100","remaining":"100","resetTime":"2030-12-29T14:50:13.110648Z"},
	"limits":[{"window":{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"},"detail":{"limit":"100","remaining":"100"}}],
	"usages":{
		"limit_5h":{"used_ratio":0.0003,"reset_time":"2030-12-24T17:50:13Z"},
		"limit_month_total":{"used_ratio":0.0226,"reset_time":"2030-12-27T14:50:13Z"},
		"limit_month_code":{"used_ratio":0.0217,"reset_time":"2030-12-27T14:50:13Z"},
		"fixture-private":{"used_ratio":0.2}
	}
}`

func checkPiPublic(t *testing.T, q Quota) {
	t.Helper()
	data, err := json.Marshal(q)
	if err != nil || strings.Contains(string(data), "fixture-private") {
		t.Fatal("private Pi data in quota response or invalid JSON")
	}
}

func TestPiKimiQuota(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "pi")
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	fixtureFile(t, filepath.Join(dir, "auth.json"), `{"kimi-coding":{"type":"oauth"}}`, 0600)
	fixtureFile(t, bin, fmt.Sprintf(`#!/bin/sh
[ "$*" = 'auth check --provider kimi-coding --json --credentials' ] || exit 1
[ "$PI_CODING_AGENT_DIR" = %q ] || exit 1
echo '{"status":"ready","provider":"kimi-coding","authType":"oauth","credentials":"fixture-private-oauth"}'
`, dir), 0700)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != "GET" || req.URL.Path != "/coding/v1/usages" || req.Header.Get("Authorization") != "Bearer fixture-private-oauth" ||
			req.UserAgent() != "KimiCLI/1.0" || req.Header.Get("Accept") != "application/json" {
			t.Error("unexpected Kimi request")
		}
		io.WriteString(w, kimiFixture)
	}))
	defer srv.Close()
	now := time.Date(2030, 12, 24, 16, 0, 0, 0, time.UTC)
	reader := NewQuotaReader(QuotaOptions{PiBin: bin, PiAgentDir: dir, Now: func() time.Time { return now },
		KimiUsageURL: srv.URL + "/coding/v1/usages", HTTPClient: srv.Client()})
	q := reader.Snapshots(t.Context(), true)[2]
	checkPiPublic(t, q)
	checkQuota(t, q, "pi", "ok", "")
	if q.Source != "kimi_coding_api" || !q.ObservedAt.Equal(now) || len(q.Meters) != 3 {
		t.Fatal("missing Kimi quota metadata or meters")
	}
	for i, want := range []struct {
		name, group string
		minutes     int64
		used        float64
		reset       string
	}{
		{"limit_5h", "kimi", 300, 0.03, "2030-12-24T17:50:13Z"},
		{"limit_month_code", "kimi_code", 0, 2.17, "2030-12-27T14:50:13Z"},
		{"limit_month_total", "kimi_total", 0, 2.26, "2030-12-27T14:50:13Z"},
	} {
		m := q.Meters[i]
		if m.Meter != want.name || m.Group != want.group || m.WindowMinutes != want.minutes ||
			math.Abs(*m.UsedPercent-want.used) > 1e-9 || math.Abs(*m.RemainingPercent-(100-want.used)) > 1e-9 ||
			m.ResetsAt.Format(time.RFC3339) != want.reset {
			t.Errorf("incorrect %s meter", want.name)
		}
	}
}

func TestPiKimiFallback(t *testing.T) {
	precise := kimiMeters([]byte(`{"usages":{"limit_5h":{"used_ratio":0}},"usage":{"limit":"unknown"}}`))
	if len(precise) != 1 || *precise[0].RemainingPercent != 100 {
		t.Fatal("malformed rounded counters hid a valid ratio")
	}
	meters := kimiMeters([]byte(`{"usages":{},"limits":[
		{"window":{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"},"detail":{"limit":"20","remaining":"15"}},
		{"window":{"duration":6,"timeUnit":"TIME_UNIT_HOUR"},"detail":{"limit":5,"remaining":0}},
		{"window":{"duration":7,"timeUnit":"TIME_UNIT_DAY"},"detail":{"limit":"20","remaining":"20"}},
		{"window":{"duration":5,"timeUnit":"unknown"},"detail":{"limit":5,"remaining":1}}
	],"usage":{"limit":"200","remaining":"50","resetTime":"2030-12-29T14:50:13.110648Z"}}`))
	if len(meters) != 4 || meters[3].ResetsAt.Format(time.RFC3339Nano) != "2030-12-29T14:50:13.110648Z" {
		t.Fatal("missing fallback meters or reset time")
	}
	for i, minutes := range []int64{300, 360, 10080, 0} {
		used := []float64{25, 100, 0, 75}[i]
		if m := meters[i]; m.WindowMinutes != minutes || m.Group != "kimi" || *m.UsedPercent != used || *m.RemainingPercent != 100-used {
			t.Errorf("bad fallback window %d", i)
		}
	}
	if len(kimiMeters([]byte(`{"usage":{"limit":10,"remaining":5}}`))) != 1 {
		t.Error("missing top-level usage")
	}
	for _, data := range []string{
		`{"usage":{"limit":"0","remaining":"0"}}`, `{"usage":{"limit":"5","remaining":"6"}}`,
		`{"usages":{"limit_5h":{"used_ratio":1.5},"limit_month_code":{"used_ratio":-1}}}`,
	} {
		if len(kimiMeters([]byte(data))) != 0 {
			t.Error("accepted invalid quota")
		}
	}
}

func TestPiKimiCredentials(t *testing.T) {
	t.Setenv("KIMI_CODING_API_KEY", "fixture-private-key")
	dir := t.TempDir()
	bin := filepath.Join(dir, "pi")
	reader := NewQuotaReader(QuotaOptions{PiBin: bin, PiAgentDir: dir})
	for _, credentials := range []string{`{"access":"fixture-private"}`, `{"apiKey":"fixture-private"}`, `{"token":"fixture-private"}`, `"fixture-private"`} {
		fixtureFile(t, bin, fmt.Sprintf(`#!/bin/sh
echo '{"status":"ready","credentials":%s}'
`, credentials), 0700)
		if token, reason := reader.piCredential(t.Context(), kimiProvider); token != "fixture-private" || reason != "" {
			t.Error("expected Pi credential to take precedence")
		}
	}
	for _, status := range []string{"invalid", "not_ready"} {
		fixtureFile(t, bin, fmt.Sprintf(`#!/bin/sh
echo '{"status":"%s","credentials":"fixture-private"}'
echo fixture-private >&2
exit 1
`, status), 0700)
		q := reader.Snapshots(t.Context(), true)[2]
		checkPiPublic(t, q)
		checkQuota(t, q, "pi", "unavailable", "auth_required")
	}
}

func TestPiKimiEndpoint(t *testing.T) {
	dir := t.TempDir()
	if kimiProvider.endpoint(dir) != "https://api.kimi.com/coding/v1/usages" {
		t.Error("incorrect default endpoint")
	}
	models := filepath.Join(dir, "models.json")
	for _, base := range []string{"http://api.kimi.com", "https://api.kimi.com.invalid", "https://api.kimi.com:8443",
		"https://api.kimi.com@other.invalid", "https://other.invalid@api.kimi.ai", "https://127.0.0.1", "https://api.kimi.com?url=x"} {
		fixtureFile(t, models, fmt.Sprintf(`{"providers":{"kimi-coding":{"baseUrl":%q}}}`, base), 0600)
		if kimiProvider.endpoint(dir) != "" {
			t.Errorf("accepted %s", base)
		}
	}
	fixtureFile(t, models, `{"providers":{"kimi-coding":{"baseUrl":"https://api.kimi.ai/coding/v1/"}}}`, 0600)
	if kimiProvider.endpoint(dir) != "https://api.kimi.ai/coding/v1/usages" {
		t.Error("incorrect alternate endpoint")
	}
}

func TestPiKimiHTTP(t *testing.T) {
	t.Setenv("KIMI_CODING_API_KEY", "fixture-private-key")
	for _, tc := range []struct {
		status int
		reason string
	}{
		{401, "auth_required"}, {403, "auth_required"}, {500, "command_failed"},
		{302, "command_failed"}, {200, "unrecognized_response"},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if req.Header.Get("Authorization") != "Bearer fixture-private-key" {
					t.Error("missing API key fallback")
				}
				if tc.status == 302 {
					w.Header().Set("Location", "/fixture-private")
				}
				w.WriteHeader(tc.status)
				if tc.status == 200 {
					io.WriteString(w, kimiFixture+strings.Repeat(" ", maxQuotaBytes))
				} else {
					io.WriteString(w, "fixture-private")
				}
			}))
			defer srv.Close()
			reader := NewQuotaReader(QuotaOptions{PiBin: filepath.Join(t.TempDir(), "missing"), KimiUsageURL: srv.URL})
			q := reader.Snapshots(t.Context(), true)[2]
			checkPiPublic(t, q)
			checkQuota(t, q, "pi", "unavailable", tc.reason)
			if calls.Load() != 1 {
				t.Error("expected one request and no redirect")
			}
		})
	}
}

func TestPiKimiTimeout(t *testing.T) {
	if NewQuotaReader(QuotaOptions{}).PiTimeout() != 10*time.Second ||
		NewQuotaReader(QuotaOptions{PiTimeout: time.Minute}).PiTimeout() != 20*time.Second {
		t.Fatal("unexpected Pi timeout bounds")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "pi")
	fixtureFile(t, filepath.Join(dir, "settings.json"), `{"defaultProvider":"kimi-coding"}`, 0600)
	fixtureFile(t, bin, "#!/bin/sh\nsleep 20 & wait\n", 0700)
	reader := NewQuotaReader(QuotaOptions{PiAgentDir: dir, PiBin: bin, PiTimeout: 200 * time.Millisecond})
	started := time.Now()
	checkQuota(t, reader.Snapshots(t.Context(), true)[2], "pi", "unavailable", "timeout")
	if time.Since(started) > 2*time.Second {
		t.Fatal("Pi auth check exceeded the request budget")
	}

	t.Setenv("KIMI_CODING_API_KEY", "fixture-private-key")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	reader = NewQuotaReader(QuotaOptions{KimiUsageURL: srv.URL, PiTimeout: 200 * time.Millisecond})
	checkQuota(t, reader.Snapshots(t.Context(), true)[2], "pi", "unavailable", "timeout")
}

func TestPiKimiCache(t *testing.T) {
	dir := t.TempDir()
	fixtureFile(t, filepath.Join(dir, "settings.json"), `{"defaultProvider":"kimi-coding"}`, 0600)
	bin := filepath.Join(dir, "pi")
	calls := filepath.Join(dir, "calls")
	fixtureFile(t, bin, fmt.Sprintf(`#!/bin/sh
echo call >> %q
echo '{"status":"ready","credentials":"fixture-private"}'
`, calls), 0700)
	var requests atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-req.Context().Done():
				return
			}
		}
		io.WriteString(w, kimiFixture)
	}))
	defer srv.Close()
	now := time.Date(2030, 12, 24, 17, 44, 0, 0, time.UTC)
	reader := NewQuotaReader(QuotaOptions{PiAgentDir: dir, PiBin: bin, KimiUsageURL: srv.URL, Now: func() time.Time { return now }})
	checkCalls := func(n int) {
		t.Helper()
		data, err := os.ReadFile(calls)
		if err != nil && !os.IsNotExist(err) || string(data) != strings.Repeat("call\n", n) || int(requests.Load()) != n {
			t.Fatalf("expected %d Pi and HTTP calls", n)
		}
	}
	checkQuota(t, reader.CachedSnapshots(t.Context())[2], "pi", "unavailable", "refresh_required")
	checkCalls(0)
	q := reader.Snapshots(t.Context(), false)[2]
	checkQuota(t, q, "pi", "pending", "")
	if !q.Refreshing {
		t.Fatal("expected an async probe")
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("probe did not start")
	}
	checkQuota(t, reader.Snapshots(t.Context(), false)[2], "pi", "pending", "")
	checkQuota(t, reader.CachedSnapshots(t.Context())[2], "pi", "unavailable", "refresh_required")
	checkCalls(1)
	close(release)
	// Wait for the shared read without launching another refresh.
	waitForPi := func() {
		reader.kimi.mu.Lock()
		pending := reader.kimi.pending
		reader.kimi.mu.Unlock()
		if pending != nil {
			<-pending
		}
	}
	waitForPi()
	now = now.Add(5*time.Minute - time.Second)
	checkQuota(t, reader.Snapshots(t.Context(), false)[2], "pi", "ok", "")
	now = now.Add(time.Second)
	checkQuota(t, reader.CachedSnapshots(t.Context())[2], "pi", "stale", "")
	checkCalls(1)
	checkQuota(t, reader.Snapshots(t.Context(), true)[2], "pi", "ok", "")
	checkCalls(2)
	now = now.Add(73 * time.Second) // Exact five-hour reset, before this cache entry expires.
	checkQuota(t, reader.CachedSnapshots(t.Context())[2], "pi", "stale", "")
	checkCalls(2)
	q = reader.Snapshots(t.Context(), false)[2]
	if q.Status != "stale" || !q.Refreshing {
		t.Fatal("expected a background refresh on reset")
	}
	waitForPi()
	checkCalls(3)
}

const deepSeekFixture = `{"is_available":true,"balance_infos":[
	{"currency":"CNY","total_balance":"41.79","granted_balance":"0.00","topped_up_balance":"41.79"},
	{"currency":"USD","total_balance":0},
	{"currency":"usd","total_balance":"1"},
	{"currency":"ZZZ","total_balance":"2"},
	{"currency":"fixture-private","total_balance":"4"},
	{"currency":"EUR","total_balance":"NaN"}],
	"message":"fixture-private"}`

func TestPiDeepSeek(t *testing.T) {
	dir := t.TempDir()
	fixtureFile(t, filepath.Join(dir, "settings.json"), `{"defaultProvider":"deepseek"}`, 0600)
	bin := filepath.Join(dir, "pi")
	fixtureFile(t, bin, `#!/bin/sh
[ "$*" = 'auth check --provider deepseek --json --credentials' ] || exit 1
echo '{"status":"ready","provider":"deepseek","authType":"api_key","credentials":"fixture-private"}'
`, 0700)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/user/balance" || r.Header.Get("Accept") != "application/json" || r.Header.Get("Authorization") != "Bearer fixture-private" {
			t.Error("unexpected DeepSeek request")
		}
		io.WriteString(w, deepSeekFixture)
	}))
	defer srv.Close()
	reader := NewQuotaReader(QuotaOptions{PiBin: bin, PiAgentDir: dir, DeepSeekBalanceURL: srv.URL + "/user/balance"})
	q := reader.Snapshots(t.Context(), true)[2]
	checkPiPublic(t, q)
	checkQuota(t, q, "pi", "ok", "")
	if q.Source != "deepseek_api" || q.Credits != nil || q.Meters == nil || len(q.Meters) != 0 || len(q.Balances) != 2 ||
		q.Balances[0] != (ProviderBalance{"deepseek", "CNY", 41.79}) || q.Balances[1] != (ProviderBalance{"deepseek", "USD", 0}) {
		t.Fatal("unexpected DeepSeek balance or credit fields")
	}
}

func TestPiDeepSeekEndpoint(t *testing.T) {
	dir := t.TempDir()
	const endpoint = "https://api.deepseek.com/user/balance"
	if deepSeekProvider.endpoint(dir) != endpoint {
		t.Error("unexpected default endpoint")
	}
	models := filepath.Join(dir, "models-store.json")
	for _, base := range []string{"https://api.kimi.com", "http://api.deepseek.com", "https://api.deepseek.com.invalid", "https://api.deepseek.com:8443", "https://api.deepseek.com@other.invalid", "https://127.0.0.1"} {
		fixtureFile(t, models, fmt.Sprintf(`{"providers":{"deepseek":{"baseUrl":%q}}}`, base), 0600)
		if deepSeekProvider.endpoint(dir) != "" {
			t.Errorf("accepted %s", base)
		}
	}
	fixtureFile(t, models, `{"providers":{"deepseek":{"baseUrl":"https://api.deepseek.com/v1/"}}}`, 0600)
	if deepSeekProvider.endpoint(dir) != endpoint {
		t.Error("invalid DeepSeek balance path")
	}
}

func TestCombinePiPreservesRefreshingAfterTimeout(t *testing.T) {
	now := time.Now()
	kimi := observed("pi", "kimi_coding_api", now, []Meter{{Meter: "limit_5h"}})
	deepSeek := observed("pi", "deepseek_api", now, []Meter{})
	deepSeek.Balances = []ProviderBalance{{Provider: "deepseek", Currency: "CNY", Amount: 1}}
	refreshing := func(q Quota) Quota {
		q.Status, q.Reason, q.Refreshing = "stale", "timeout", true
		return q
	}
	for _, tc := range []struct {
		kimi, deepSeek, want Quota
	}{
		{kimi, refreshing(deepSeek), kimi},
		{refreshing(kimi), deepSeek, deepSeek},
	} {
		got := combinePi(tc.kimi, tc.deepSeek)
		checkQuota(t, got, "pi", "ok", "")
		if got.Source != tc.want.Source || !got.Refreshing || len(got.Meters) != len(tc.want.Meters) || len(got.Balances) != len(tc.want.Balances) {
			t.Errorf("expected %s data with refresh in progress, got %+v", tc.want.Source, got)
		}
	}
}

func TestPiProviderCombination(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "fixture-private-deepseek")
	t.Setenv("KIMI_CODING_API_KEY", "fixture-private-kimi")
	for _, tc := range []struct {
		name                   string
		kimiCode, deepSeekCode int
		source                 string
	}{
		{"both", 200, 200, "pi_providers"},
		{"kimi_auth", 401, 200, "deepseek_api"},
		{"deepseek_auth", 200, 403, "kimi_coding_api"},
		{"deepseek_error", 200, 500, "kimi_coding_api"},
		{"kimi_timeout", 0, 200, "deepseek_api"},
		{"deepseek_timeout", 200, 0, "kimi_coding_api"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			both := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				code, body, key := tc.kimiCode, kimiFixture, "kimi"
				if r.URL.Path == "/deepseek" {
					code, body, key = tc.deepSeekCode, deepSeekFixture, "deepseek"
				}
				if r.Header.Get("Authorization") != "Bearer fixture-private-"+key {
					t.Error("wrong provider credential")
				}
				// Neither response can complete until both requests are in flight.
				if calls.Add(1) == 2 {
					close(both)
				}
				select {
				case <-both:
				case <-r.Context().Done():
					return
				}
				if code == 0 {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(code)
				io.WriteString(w, body)
			}))
			defer srv.Close()
			reader := NewQuotaReader(QuotaOptions{PiBin: filepath.Join(t.TempDir(), "absent"), KimiUsageURL: srv.URL + "/kimi",
				DeepSeekBalanceURL: srv.URL + "/deepseek", PiTimeout: time.Second, Now: func() time.Time { return time.Date(2030, 12, 24, 16, 0, 0, 0, time.UTC) }})
			checkQuota(t, reader.CachedSnapshots(t.Context())[2], "pi", "unavailable", "refresh_required")
			if calls.Load() != 0 {
				t.Error("cache-only request probed Pi")
			}
			qs := reader.Snapshots(t.Context(), true)
			if len(qs) != 3 || qs[0].Driver != "claude" || qs[1].Driver != "codex" || calls.Load() != 2 {
				t.Fatal("incorrect quota slots or probe count")
			}
			q := qs[2]
			checkPiPublic(t, q)
			checkQuota(t, q, "pi", "ok", "")
			if q.Source != tc.source || (len(q.Meters) > 0) != (tc.kimiCode == 200) || (len(q.Balances) > 0) != (tc.deepSeekCode == 200) {
				t.Fatal("expected only successful provider data")
			}
			if tc.name == "both" {
				if cached := reader.CachedSnapshots(t.Context())[2]; cached.Source != "pi_providers" || calls.Load() != 2 {
					t.Fatal("missing cached provider data")
				}
				t.Setenv("KIMI_CODING_API_KEY", "")
				if cached := reader.Snapshots(t.Context(), false)[2]; cached.Source != "deepseek_api" || len(cached.Meters) != 0 || calls.Load() != 2 {
					t.Fatal("removed provider still visible")
				}
			}
		})
	}
}

func TestPiDeepSeekAuthFailure(t *testing.T) {
	dir := t.TempDir()
	fixtureFile(t, filepath.Join(dir, "auth.json"), `{"deepseek":{"type":"api_key"}}`, 0600)
	bin := filepath.Join(dir, "pi")
	fixtureFile(t, bin, `#!/bin/sh
echo '{"status":"ready","provider":"deepseek","credentials":"fixture-private"}'
`, 0700)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fixture-private", http.StatusUnauthorized)
	}))
	defer srv.Close()
	reader := NewQuotaReader(QuotaOptions{PiBin: bin, PiAgentDir: dir, DeepSeekBalanceURL: srv.URL})
	q := reader.Snapshots(t.Context(), true)[2]
	checkPiPublic(t, q)
	checkQuota(t, q, "pi", "unavailable", "auth_required")
	if q.Source != "deepseek_api" {
		t.Error("missing provider for authentication hint")
	}
}
