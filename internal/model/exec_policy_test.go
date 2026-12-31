package model

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestExecutionPolicyReservedNames(t *testing.T) {
	for _, key := range strings.Fields(`PYTHONSTARTUP PERL5LIB PERLLIB RUBYLIB RUBYOPT PERL5OPT NODE_PATH
		GIT_SSH_COMMAND GIT_SSH GIT_EXEC_PATH GIT_TEMPLATE_DIR GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT
		GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_CONFIG_KEY_0 GIT_CONFIG_VALUE_0 GIT_ASKPASS SSH_ASKPASS
		GIT_EXTERNAL_DIFF GIT_PROXY_COMMAND ZDOTDIR PROMPT_COMMAND CDPATH FPATH OPENSSL_CONF GCONV_PATH HOSTALIASES`) {
		if safeEnvName(key) || safeEnvName(strings.ToLower(key)) {
			t.Fatalf("accepted %s", key)
		}
	}
	for _, key := range strings.Fields(`PATH HOME USER LOGNAME SHELL TMPDIR XDG_CONFIG_HOME XDG_DATA_HOME
		XDG_CACHE_HOME XDG_STATE_HOME CODEX_HOME CLAUDE_CONFIG_DIR PI_CODING_AGENT_DIR`) {
		p := &ExecutionPolicy{EnvMode: "allowlist"}
		if !slices.Contains(p.Environment([]string{key + "=host"}), key+"=host") {
			t.Fatalf("missing runtime key %s", key)
		}
		p.EnvSet = map[string]string{key: "override"}
		if p.Validate() == nil {
			t.Fatalf("accepted static override of %s", key)
		}
	}
}

func TestExecutionPolicyJSONRoundTrip(t *testing.T) {
	var decoded ExecutionPolicy
	if err := decoded.UnmarshalJSON([]byte(`{"env_set":{"A":"nullable"}}` + "\n")); err != nil || decoded.EnvSet["A"] != "nullable" {
		t.Fatalf("valid string rejected: %v", err)
	}
	if err := decoded.UnmarshalJSON([]byte(" null\n")); err != nil || decoded.ConfiguresEnv() {
		t.Fatal("top-level null did not clear the policy")
	}
	a := &ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"A"}}
	b := &ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"B"}}
	p := MergeExecutionPolicy(a, b)
	raw, err := json.Marshal(p)
	if err != nil || json.Unmarshal(raw, &decoded) != nil || decoded.EnvMode != "allowlist" || !reflect.DeepEqual(p, &decoded) {
		t.Fatal("empty intersection changed during JSON round trip")
	}
}

func TestExecutionPolicyValidation(t *testing.T) {
	for _, key := range []string{"", "0bad", "A=B", "NO-KEY", "VAR*", "名", strings.Repeat("a", 129), "LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "DYLD_INSERT_LIBRARIES", "BASH_ENV", "ENV", "IFS", "TERRACE_TEST", "NODE_OPTIONS"} {
		for _, p := range []*ExecutionPolicy{{EnvAllowlist: []string{key}}, {EnvSet: map[string]string{key: "x"}}} {
			if p.Validate() == nil {
				t.Fatalf("accepted %q", key)
			}
		}
	}
	for _, v := range []string{"a\nb", "a\rb", "a\x00b", strings.Repeat("a", 4097)} {
		p := ExecutionPolicy{EnvSet: map[string]string{"OK": v}}
		if err := p.Validate(); err == nil || strings.Contains(err.Error(), v) {
			t.Fatal("accepted or disclosed value")
		}
	}
	for _, p := range []*ExecutionPolicy{{EnvMode: "inherit"}, {EnvAllowlist: make([]string, 129)}} {
		if p.Validate() == nil {
			t.Fatal("accepted invalid policy")
		}
	}
	for _, raw := range []string{`{"env_mod":"allowlist"}`, `{"env_mode":null}`, `{"env_set":{"KEY":null}}`} {
		if err := json.Unmarshal([]byte(raw), &ExecutionPolicy{}); err == nil {
			t.Fatal("accepted malformed field")
		}
	}
	if err := json.Unmarshal([]byte(`{"env_set":{"KEY":"null"}}`), &ExecutionPolicy{}); err != nil {
		t.Fatal(err)
	}
	if err := (&ExecutionPolicy{EnvMode: "allowlist", EnvSet: map[string]string{strings.Repeat("_", 128): strings.Repeat("a", 4096)}}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestMergeExecutionPolicy(t *testing.T) {
	if MergeExecutionPolicy(nil, &ExecutionPolicy{}) != nil {
		t.Fatal("legacy")
	}
	a := &ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"B", "A", "B"}, Unrestricted: new(false), EnvSet: map[string]string{"X": "base"}}
	b := &ExecutionPolicy{EnvMode: "allowlist", EnvAllowlist: []string{"B", "C"}, Unrestricted: new(true), EnvSet: map[string]string{"X": "override", "Y": "new"}}
	for _, p := range []*ExecutionPolicy{MergeExecutionPolicy(a, b), MergeExecutionPolicy(b, a)} {
		if !p.RestrictsExecution() || p.EnvMode != "allowlist" || !slices.Equal(p.EnvAllowlist, []string{"B"}) {
			t.Fatal("policy widened")
		}
	}
	p := MergeExecutionPolicy(a, b)
	if p.EnvSet["X"] != "override" || p.EnvSet["Y"] != "new" {
		t.Fatal("overlay")
	}
	*p.Unrestricted = true
	p.EnvSet["X"] = "mutated"
	if !a.RestrictsExecution() || a.EnvSet["X"] != "base" || a.EnvAllowlist[0] != "B" {
		t.Fatal("mutated source")
	}
	for _, p := range []*ExecutionPolicy{MergeExecutionPolicy(a, nil), MergeExecutionPolicy(nil, a)} {
		if !slices.Equal(p.EnvAllowlist, []string{"A", "B"}) {
			t.Fatal("single allowlist")
		}
	}
	p = MergeExecutionPolicy(a, &ExecutionPolicy{EnvMode: "allowlist"})
	if !p.ConfiguresEnv() || len(p.EnvAllowlist) != 0 {
		t.Fatal("empty allowlist")
	}
}

func TestExecutionPolicyRunner(t *testing.T) {
	for _, raw := range []string{`{"sandbox_mode":null}`, `{"runner_bridge":null}`, `{"sandbox_mode":"BWRAP"}`, `{"runner_bridge":"bad name"}`, `{"runner_bridge":"../runner"}`, `{"runner_bridge":"` + strings.Repeat("x", 129) + `"}`} {
		var p ExecutionPolicy
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	a := &ExecutionPolicy{RunnerBridge: "runner:1"}
	b := &ExecutionPolicy{SandboxMode: "bwrap"}
	for _, p := range []*ExecutionPolicy{MergeExecutionPolicy(a, b), MergeExecutionPolicy(b, a), MergeExecutionPolicy(a, MergeExecutionPolicy(a, b))} {
		q, err := p.Normalize()
		if err != nil || q == nil || q.RunnerBridge != "runner:1" || q.SandboxMode != "bwrap" || q.ValidateLocalExecution() == nil {
			t.Fatalf("lost placement: %+v", q)
		}
	}
	conflict := MergeExecutionPolicy(a, &ExecutionPolicy{RunnerBridge: "runner:2"})
	if conflict.Validate() == nil || MergeExecutionPolicy(conflict, a).Validate() == nil {
		t.Fatal("runner conflict cleared")
	}
	var old ExecutionPolicy
	if err := json.Unmarshal([]byte(`{"env_mode":"allowlist"}`), &old); err != nil || old.ValidateLocalExecution() != nil {
		t.Fatal("old policy rejected")
	}
}

func TestTurnIdentityAudience(t *testing.T) {
	const name = "TERRACE_TURN_IDENTITY_TOKEN"
	for _, p := range []ExecutionPolicy{{EnvAllowlist: []string{name}}, {EnvSet: map[string]string{name: "override"}}} {
		if p.Validate() == nil {
			t.Fatal("reserved token allowed")
		}
	}
	for _, aud := range []string{"!conflict", " ", "x\n", "a+b", strings.Repeat("a", 129)} {
		if (&ExecutionPolicy{TurnIdentityAudience: aud}).Validate() == nil {
			t.Fatal("invalid audience allowed")
		}
	}
	if json.Unmarshal([]byte(`{"turn_identity_audience":null}`), new(ExecutionPolicy)) == nil {
		t.Fatal("null allowed")
	}
	a := &ExecutionPolicy{TurnIdentityAudience: "https://example.test/read-only_v1"}
	b := &ExecutionPolicy{TurnIdentityAudience: "different"}
	if MergeExecutionPolicy(nil, nil) != nil {
		t.Fatal("enabled by default")
	}
	for _, p := range []*ExecutionPolicy{MergeExecutionPolicy(a, nil), MergeExecutionPolicy(nil, a), MergeExecutionPolicy(a, a)} {
		got, err := p.Normalize()
		if err != nil || !reflect.DeepEqual(got, a) {
			t.Fatal("lost audience")
		}
	}
	conflict := MergeExecutionPolicy(a, b)
	if conflict.Validate() == nil || MergeExecutionPolicy(conflict, a).Validate() == nil {
		t.Fatal("conflict cleared")
	}
}
