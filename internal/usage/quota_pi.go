package usage

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/text/currency"
)

type piProvider struct {
	name, keyEnv, base, path string
}

var (
	kimiProvider     = piProvider{"kimi-coding", "KIMI_CODING_API_KEY", "https://api.kimi.com/coding/v1", "usages"}
	deepSeekProvider = piProvider{"deepseek", "DEEPSEEK_API_KEY", "https://api.deepseek.com", "user/balance"}
)

// Only inspect the local provider selection. Pi owns credential refresh.
func configuredPiProviders(dir string) (kimi, deepSeek bool) {
	kimi = strings.TrimSpace(os.Getenv(kimiProvider.keyEnv)) != ""
	deepSeek = strings.TrimSpace(os.Getenv(deepSeekProvider.keyEnv)) != ""
	if kimi && deepSeek || !filepath.IsAbs(dir) {
		return kimi, deepSeek
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return kimi, deepSeek
	}
	defer root.Close()
	var settings struct{ DefaultProvider string }
	data, _ := readQuotaFile(root, "settings.json", false)
	if json.Unmarshal(data, &settings) == nil {
		kimi = kimi || settings.DefaultProvider == kimiProvider.name
		deepSeek = deepSeek || settings.DefaultProvider == deepSeekProvider.name
	}
	var auth map[string]any
	data, _ = readQuotaFile(root, "auth.json", false)
	if json.Unmarshal(data, &auth) != nil {
		return kimi, deepSeek
	}
	hasAuth := func(provider piProvider) bool {
		switch entry := auth[provider.name].(type) {
		case map[string]any:
			return len(entry) > 0
		case string:
			return strings.TrimSpace(entry) != ""
		}
		return false
	}
	return kimi || hasAuth(kimiProvider), deepSeek || hasAuth(deepSeekProvider)
}

func (r *QuotaReader) piCredential(ctx context.Context, provider piProvider) (token, reason string) {
	path, err := exec.LookPath(r.options.PiBin)
	if err != nil {
		if key := strings.TrimSpace(os.Getenv(provider.keyEnv)); key != "" {
			return key, ""
		}
		return "", "cli_missing"
	}
	cmd := exec.CommandContext(ctx, path, "auth", "check", "--provider", provider.name, "--json", "--credentials")
	if filepath.IsAbs(r.options.PiAgentDir) {
		cmd.Env = append(cmd.Environ(), "PI_CODING_AGENT_DIR="+r.options.PiAgentDir)
	}
	data, err := runQuotaQuery(cmd)
	if ctx.Err() != nil || errors.Is(err, exec.ErrWaitDelay) {
		return "", "timeout"
	}
	var result struct {
		Status, Provider string
		Credentials      json.RawMessage
	}
	// Pi can report an authentication failure with a nonzero exit status.
	parsed := json.Unmarshal(data, &result) == nil
	if parsed && (result.Status == "not_ready" || result.Status == "invalid") {
		return "", "auth_required"
	}
	if err != nil {
		return "", "command_failed"
	}
	if !parsed || result.Status != "ready" || (result.Provider != "" && result.Provider != provider.name) {
		return "", "unrecognized_response"
	}
	if json.Unmarshal(result.Credentials, &token) != nil {
		var fields struct{ Access, Token, APIKey string }
		if json.Unmarshal(result.Credentials, &fields) == nil {
			token = cmp.Or(fields.Access, fields.Token, fields.APIKey)
		}
	}
	if token = strings.TrimSpace(token); token == "" {
		return "", "auth_required"
	}
	return token, ""
}

func (p piProvider) endpoint(dir string) string {
	base := p.base
	if filepath.IsAbs(dir) {
		if root, err := os.OpenRoot(dir); err == nil {
			defer root.Close()
			for _, name := range []string{"models-store.json", "models.json"} {
				var models struct {
					Providers map[string]struct{ BaseURL string }
				}
				data, _ := readQuotaFile(root, name, false)
				if json.Unmarshal(data, &models) == nil && models.Providers[p.name].BaseURL != "" {
					base = models.Providers[p.name].BaseURL
					break
				}
			}
		}
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	switch {
	case p == kimiProvider && (u.Host == "api.kimi.com" || u.Host == "api.kimi.ai"):
	case p == deepSeekProvider && u.Host == "api.deepseek.com":
		// The account endpoint is outside the optional OpenAI-compatible /v1 prefix.
		if strings.TrimRight(u.Path, "/") == "/v1" {
			u.Path, u.RawPath = "", ""
		}
	default:
		return ""
	}
	return u.JoinPath(p.path).String()
}

func (r *QuotaReader) piRequest(ctx context.Context, provider piProvider, endpoint string) ([]byte, string) {
	if endpoint == "" {
		endpoint = provider.endpoint(r.options.PiAgentDir)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if endpoint == "" || err != nil {
		return nil, "command_failed"
	}
	token, reason := r.piCredential(ctx, provider)
	if reason != "" {
		return nil, reason
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if provider == kimiProvider {
		req.Header.Set("User-Agent", "KimiCLI/1.0")
	}
	req.Header.Set("Accept", "application/json")
	// Never forward the bearer token to a redirect target.
	client := *cmp.Or(r.options.HTTPClient, http.DefaultClient)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, piRequestFailure(ctx, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, "auth_required"
	case http.StatusOK:
	default:
		return nil, "command_failed"
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxQuotaBytes+1))
	if err != nil {
		return nil, piRequestFailure(ctx, err)
	}
	if len(data) > maxQuotaBytes {
		return nil, "unrecognized_response"
	}
	return data, ""
}

func piRequestFailure(ctx context.Context, err error) string {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "command_failed"
}

func (r *QuotaReader) readKimi(ctx context.Context, observedAt time.Time) Quota {
	data, reason := r.piRequest(ctx, kimiProvider, r.options.KimiUsageURL)
	if reason != "" {
		return unavailable("pi", reason)
	}
	meters := kimiMeters(data)
	if len(meters) == 0 {
		return unavailable("pi", "unrecognized_response")
	}
	return observed("pi", "kimi_coding_api", observedAt, meters)
}

func (r *QuotaReader) readDeepSeek(ctx context.Context, observedAt time.Time) Quota {
	data, reason := r.piRequest(ctx, deepSeekProvider, r.options.DeepSeekBalanceURL)
	if reason != "" {
		q := unavailable("pi", reason)
		if reason == "auth_required" {
			q.Source = "deepseek_api"
		}
		return q
	}
	var response struct {
		Infos []struct {
			Currency string
			Total    json.RawMessage `json:"total_balance"`
		} `json:"balance_infos"`
	}
	if json.Unmarshal(data, &response) != nil {
		return unavailable("pi", "unrecognized_response")
	}
	q := observed("pi", "deepseek_api", observedAt, []Meter{})
	for _, info := range response.Infos {
		unit, err := currency.ParseISO(info.Currency)
		amount := creditBalance(info.Total)
		if err != nil || unit == (currency.Unit{}) || unit.String() != info.Currency || amount == nil {
			continue
		}
		q.Balances = append(q.Balances, ProviderBalance{Provider: "deepseek", Currency: info.Currency, Amount: *amount})
	}
	if len(q.Balances) == 0 {
		return unavailable("pi", "unrecognized_response")
	}
	return q
}

func combinePi(kimi, deepSeek Quota) Quota {
	switch {
	case kimi.Driver == "" && deepSeek.Driver == "":
		return unavailable("pi", "multi_provider")
	case kimi.Driver == "":
		return deepSeek
	case deepSeek.Driver == "":
		return kimi
	}
	// Preserve successful data even when the other provider times out.
	result := kimi
	switch {
	case kimi.Status == "ok" && deepSeek.Reason == "timeout":
		result = kimi
	case deepSeek.Status == "ok" && kimi.Reason == "timeout":
		result = deepSeek
	case kimi.ObservedAt != nil && deepSeek.ObservedAt != nil:
		result.Source, result.Balances = "pi_providers", deepSeek.Balances
		if deepSeek.Status == "stale" {
			result.Status = "stale"
		}
		if deepSeek.ObservedAt.Before(*kimi.ObservedAt) {
			result.ObservedAt = deepSeek.ObservedAt
		}
	case deepSeek.ObservedAt != nil:
		result = deepSeek
	case kimi.ObservedAt == nil && (deepSeek.Status == "pending" || deepSeek.Reason == "auth_required"):
		result = deepSeek
	}
	result.Refreshing = kimi.Refreshing || deepSeek.Refreshing
	return result
}

type kimiDetail struct {
	Limit, Remaining json.Number
	ResetTime        json.RawMessage
}

func (d kimiDetail) appendMeter(meters []Meter, name string, minutes int64) []Meter {
	limit, err := d.Limit.Float64()
	if err != nil || limit <= 0 {
		return meters
	}
	remaining, err := d.Remaining.Float64()
	if err != nil || remaining < 0 || remaining > limit {
		return meters
	}
	used := (limit - remaining) / limit * 100
	m := usageMeter(name, &used, minutes, quotaTime(d.ResetTime))
	m.Group = "kimi"
	return append(meters, m)
}

func kimiMeters(data []byte) []Meter {
	var response struct {
		Usages map[string]json.RawMessage
	}
	if json.Unmarshal(data, &response) != nil {
		return nil
	}
	var meters []Meter
	// Only these identifiers can enter the API. Keep a stable display order.
	for _, spec := range []struct {
		name, group string
		minutes     int64
	}{
		{"limit_5h", "kimi", 300},
		{"limit_month_code", "kimi_code", 0},
		{"limit_month_total", "kimi_total", 0},
	} {
		var usage struct {
			Ratio *float64        `json:"used_ratio"`
			Reset json.RawMessage `json:"reset_time"`
		}
		if json.Unmarshal(response.Usages[spec.name], &usage) != nil ||
			usage.Ratio == nil || *usage.Ratio < 0 || *usage.Ratio > 1 {
			continue
		}
		used := *usage.Ratio * 100
		m := usageMeter(spec.name, &used, spec.minutes, quotaTime(usage.Reset))
		m.Group = spec.group
		meters = append(meters, m)
	}
	if len(meters) > 0 {
		return meters
	}
	// The rounded counters can have a different shape from the precise
	// ratios. Decode them only when the latter are unavailable.
	var fallback struct {
		Limits []struct {
			Window struct {
				Duration int64
				TimeUnit string
			}
			Detail kimiDetail
		}
		Usage kimiDetail
	}
	if json.Unmarshal(data, &fallback) != nil {
		return nil
	}
	for _, entry := range fallback.Limits {
		var unit int64
		switch entry.Window.TimeUnit {
		case "TIME_UNIT_MINUTE":
			unit = 1
		case "TIME_UNIT_HOUR":
			unit = 60
		case "TIME_UNIT_DAY":
			unit = 1440
		default:
			continue
		}
		if n := entry.Window.Duration; n > 0 && n <= math.MaxInt64/unit {
			meters = entry.Detail.appendMeter(meters, "limit", n*unit)
		}
	}
	return fallback.Usage.appendMeter(meters, "usage", 0)
}
