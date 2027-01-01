package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// ExecutionPolicy narrows a workspace turn. EnvSet is stored as plain text
// and must only contain non-secret configuration.
type ExecutionPolicy struct {
	TurnIdentityAudience string            `json:"turn_identity_audience,omitempty"`
	RunnerBridge         string            `json:"runner_bridge,omitempty"`
	SandboxMode          string            `json:"sandbox_mode,omitempty"`
	EnvMode              string            `json:"env_mode,omitempty"`
	EnvAllowlist         []string          `json:"env_allowlist,omitempty"`
	EnvSet               map[string]string `json:"env_set,omitempty"`
	Unrestricted         *bool             `json:"unrestricted,omitempty"`
}

var audiencePattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,128}$`)

func (p *ExecutionPolicy) NeedsTurnIdentity() bool { return p != nil && p.TurnIdentityAudience != "" }

var runnerSelector = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// An invalid selector keeps a conflict sticky across subsequent merges and serialization.
const conflictingRequirement = "!conflict"

func (p *ExecutionPolicy) RequiresBridge() bool {
	return p != nil && (p.RunnerBridge != "" || p.SandboxMode != "")
}

func (p *ExecutionPolicy) ValidateLocalExecution() error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.RequiresBridge() {
		return errors.New("exec_policy requires a runner bridge; local execution forbidden")
	}
	return nil
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func safeEnvName(name string) bool {
	if !envName.MatchString(name) {
		return false
	}
	key := strings.ToUpper(name)
	switch key {
	case "BASH_ENV", "ENV", "IFS", "SHELLOPTS", "BASHOPTS", "ZDOTDIR", "PROMPT_COMMAND", "CDPATH", "FPATH",
		"NODE_OPTIONS", "NODE_PATH", "PYTHONPATH", "PYTHONHOME", "PYTHONSTARTUP", "PYTHONUSERBASE",
		"RUBYLIB", "RUBYOPT", "PERL5LIB", "PERLLIB", "PERL5OPT", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS",
		"GIT_SSH_COMMAND", "GIT_SSH", "GIT_EXEC_PATH", "GIT_TEMPLATE_DIR", "GIT_CONFIG", "GIT_ASKPASS",
		"SSH_ASKPASS", "GIT_EXTERNAL_DIFF", "GIT_PROXY_COMMAND", "GIT_EDITOR", "GIT_SEQUENCE_EDITOR", "GIT_PAGER",
		"OPENSSL_CONF", "OPENSSL_MODULES", "OPENSSL_ENGINES", "GCONV_PATH", "HOSTALIASES":
		return false
	}
	return !strings.HasPrefix(key, "GIT_CONFIG_") && !strings.HasPrefix(key, "LD_") && !strings.HasPrefix(key, "DYLD_") && !strings.HasPrefix(key, "TERRACE_")
}

// RuntimeConfigError distinguishes permanent configuration faults from
// failures reading the same policy from storage.
type RuntimeConfigError string

func (e RuntimeConfigError) Error() string { return string(e) }

func (p *ExecutionPolicy) Validate() error {
	if p == nil {
		return nil
	}
	if p.NeedsTurnIdentity() && !audiencePattern.MatchString(p.TurnIdentityAudience) {
		return RuntimeConfigError("invalid or conflicting exec_policy turn_identity_audience")
	}
	if p.RunnerBridge == conflictingRequirement {
		return RuntimeConfigError("conflicting exec_policy runner_bridge requirements")
	}
	if p.RunnerBridge != "" && !runnerSelector.MatchString(p.RunnerBridge) {
		return RuntimeConfigError("invalid exec_policy runner_bridge")
	}
	if p.SandboxMode != "" && p.SandboxMode != "bwrap" {
		return RuntimeConfigError("invalid exec_policy sandbox_mode")
	}
	if p.EnvMode != "" && p.EnvMode != "allowlist" {
		return RuntimeConfigError("invalid exec_policy env_mode")
	}
	if len(p.EnvAllowlist) > 128 || len(p.EnvSet) > 128 {
		return RuntimeConfigError("too many exec_policy variables")
	}
	for _, k := range p.EnvAllowlist {
		if !safeEnvName(k) {
			return RuntimeConfigError("invalid or reserved env_allowlist name")
		}
	}
	for k, v := range p.EnvSet {
		if !safeEnvName(k) || runtimePath(strings.ToUpper(k)) {
			return RuntimeConfigError("invalid or reserved env_set name")
		}
		if len(v) > 4096 || strings.ContainsAny(v, "\x00\r\n") || !utf8.ValidString(v) {
			return RuntimeConfigError("invalid env_set value")
		}
	}
	return nil
}

// Reject misspelled fields and malformed policies at every JSON boundary,
// including detached launches and runner offers. Never echo supplied values.
func (p *ExecutionPolicy) UnmarshalJSON(data []byte) error {
	type wire ExecutionPolicy
	var decoded wire
	// encoding/json otherwise treats null strings as empty, which can
	// accidentally restore inheritance or turn null into a static value.
	data = bytes.TrimSpace(data)
	if bytes.Contains(data, []byte("null")) && !bytes.Equal(data, []byte("null")) {
		tokens := json.NewDecoder(bytes.NewReader(data))
		for {
			token, err := tokens.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil || token == nil {
				return errors.New("invalid null inside exec_policy")
			}
		}
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&decoded) != nil {
		return errors.New("invalid exec_policy")
	}
	*p = ExecutionPolicy(decoded)
	return p.Validate()
}

// Normalize returns an independent copy. An empty object clears a stored policy.
func (p *ExecutionPolicy) Normalize() (*ExecutionPolicy, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if p == nil || p.EnvMode == "" && len(p.EnvAllowlist) == 0 && len(p.EnvSet) == 0 && p.Unrestricted == nil && !p.RequiresBridge() && !p.NeedsTurnIdentity() {
		return nil, nil
	}
	q := *p
	q.EnvAllowlist = slices.Clone(p.EnvAllowlist)
	slices.Sort(q.EnvAllowlist)
	q.EnvAllowlist = slices.Compact(q.EnvAllowlist)
	q.EnvSet = maps.Clone(p.EnvSet)
	if p.Unrestricted != nil {
		q.Unrestricted = new(*p.Unrestricted)
	}
	return &q, nil
}

func (p *ExecutionPolicy) RestrictsExecution() bool {
	return p != nil && p.Unrestricted != nil && !*p.Unrestricted
}

func (p *ExecutionPolicy) ConfiguresEnv() bool {
	return p != nil && (p.EnvMode == "allowlist" || len(p.EnvSet) > 0)
}

// MergeExecutionPolicy combines validated policies. Only an explicit false
// changes the runtime's permission decision. Host access can only narrow.
func MergeExecutionPolicy(project, binding *ExecutionPolicy) *ExecutionPolicy {
	var out ExecutionPolicy
	for _, p := range []*ExecutionPolicy{project, binding} {
		if p == nil {
			continue
		}
		if p.NeedsTurnIdentity() {
			if out.NeedsTurnIdentity() && out.TurnIdentityAudience != p.TurnIdentityAudience {
				out.TurnIdentityAudience = conflictingRequirement
			} else {
				out.TurnIdentityAudience = p.TurnIdentityAudience
			}
		}
		if p.RunnerBridge != "" {
			if out.RunnerBridge != "" && out.RunnerBridge != p.RunnerBridge {
				out.RunnerBridge = conflictingRequirement
			} else {
				out.RunnerBridge = p.RunnerBridge
			}
		}
		if p.SandboxMode != "" {
			out.SandboxMode = p.SandboxMode
		}
		if p.Unrestricted != nil && !out.RestrictsExecution() {
			out.Unrestricted = new(*p.Unrestricted)
		}
		if p.EnvMode == "allowlist" {
			if out.EnvMode == "" {
				out.EnvMode = "allowlist"
				out.EnvAllowlist = slices.Clone(p.EnvAllowlist)
				slices.Sort(out.EnvAllowlist)
				out.EnvAllowlist = slices.Compact(out.EnvAllowlist)
			} else {
				out.EnvAllowlist = slices.DeleteFunc(out.EnvAllowlist, func(k string) bool { return !slices.Contains(p.EnvAllowlist, k) })
			}
		}
		if len(p.EnvSet) > 0 {
			if out.EnvSet == nil {
				out.EnvSet = make(map[string]string)
			}
			maps.Copy(out.EnvSet, p.EnvSet)
		}
	}
	if !out.NeedsTurnIdentity() && !out.RequiresBridge() && !out.ConfiguresEnv() && out.Unrestricted == nil {
		return nil
	}
	if len(out.EnvAllowlist) == 0 {
		out.EnvAllowlist = nil
	}
	return &out
}

func runtimePath(key string) bool {
	switch key {
	case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME",
		"CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR":
		return true
	}
	return false
}

// Environment filters inherited entries with a validated policy. Trusted
// process wiring wins over static settings and each key appears only once.
func (p *ExecutionPolicy) Environment(inherited []string, extra ...string) []string {
	if !p.ConfiguresEnv() && len(extra) == 0 {
		return inherited
	}
	env := make(map[string]string)
	filter := p != nil && p.EnvMode == "allowlist"
	if filter {
		env["PATH"] = "/usr/local/bin:/usr/bin:/bin"
	}
	for _, pair := range inherited {
		key, value, _ := strings.Cut(pair, "=")
		if !filter || runtimePath(key) || key == "LANG" || key == "LC_ALL" || key == "LC_CTYPE" || key == "TERM" || slices.Contains(p.EnvAllowlist, key) {
			env[key] = value
		}
	}
	if p != nil {
		maps.Copy(env, p.EnvSet)
	}
	for _, pair := range extra {
		key, value, _ := strings.Cut(pair, "=")
		env[key] = value
	}
	result := make([]string, 0, len(env))
	for _, key := range slices.Sorted(maps.Keys(env)) {
		result = append(result, key+"="+env[key])
	}
	return result
}
