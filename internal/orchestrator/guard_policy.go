package orchestrator

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

const GuardFile = "guardrails.json"

// A malformed file must not silently turn off protection. Require an explicit
// enable flag and reject null, duplicate and unknown settings.
func ParseGuardPolicy(raw []byte) (GuardPolicy, error) {
	var p GuardPolicy
	bad := errors.New("invalid guardrail settings")
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return p, bad
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return p, bad
		}
		name, ok := key.(string)
		if !ok || seen[name] || name != strings.ToLower(name) {
			return p, bad
		}
		seen[name] = true
		var v json.RawMessage
		if d.Decode(&v) != nil || string(v) == "null" {
			return p, bad
		}
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !seen["enabled"] || !json.Valid(raw) || d.Decode(&p) != nil || !p.Valid() {
		return p, bad
	}
	return p, nil
}

var defaultGuardPolicy = GuardPolicy{Timing: model.Timing{StallMinutes: 30, WallMinutes: 180}, WindowMinutes: 1440}

func (o *Orchestrator) LoadGuards(dir string) {
	p := defaultGuardPolicy
	raw, err := os.ReadFile(filepath.Join(dir, GuardFile))
	if err == nil {
		p, err = ParseGuardPolicy(raw)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		o.ConfigureGuards(GuardPolicy{}, "Cannot load guardrail policy")
		return
	}
	o.ConfigureGuards(p, "")
}
