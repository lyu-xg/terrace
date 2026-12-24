package orchestrator

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
	"gopkg.in/yaml.v3"
)

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

var familyModels = []struct {
	family  string
	pattern *regexp.Regexp
}{
	{"openai", regexp.MustCompile(`^(?:openai/)?(?:gpt-[0-9]+(?:[.][0-9]+)*|o[134]|codex-[0-9]+)(?:-[a-z0-9]+)*$`)},
	{"anthropic", regexp.MustCompile(`^(?:anthropic/)?claude-(?:(?:opus|sonnet|haiku)-)?[0-9]+(?:[.-][a-z0-9]+)*$`)},
	{"google", regexp.MustCompile(`^(?:google/)?(?:gemini|gemma)-[0-9]+(?:[.-][a-z0-9]+)*$`)},
}

func strictFamily(name string) (string, bool) {
	name = strings.ToLower(name)
	if strings.ContainsAny(name, " \t\n") || strings.Count(name, "/") > 1 {
		return "", false
	}
	for _, f := range familyModels {
		if f.pattern.MatchString(name) {

			if strings.Contains(name, "-auto") || strings.Contains(name, "-default") || strings.Contains(name, "-latest") || strings.Count(name, "gpt")+strings.Count(name, "gemini")+strings.Count(name, "gemma")+strings.Count(name, "claude") > 1 {
				return "", false
			}
			return f.family, true
		}
	}
	return "", false
}

func reviewAllowed(writer, reviewer ComparisonRuntime, cooperative bool) bool {
	a, ok := strictFamily(writer.Model)
	b, known := strictFamily(reviewer.Model)
	hardness := driverReadOnlyHardness(reviewer.Driver)
	if writer.Driver == "codex" && a != "openai" || writer.Driver == "claude" && a != "anthropic" || reviewer.Driver == "codex" && b != "openai" || reviewer.Driver == "claude" && b != "anthropic" {
		return false
	}
	return writer.Bridge == "" && reviewer.Bridge == "" && ok && known && a != b && driverReadOnlyHardness(writer.Driver) != "unknown" && (hardness == "strict" || cooperative && hardness == "plan_only")
}

type finding struct {
	Severity string `json:"severity"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Summary  string `json:"summary"`
}
type reviewVerdict struct {
	Version  int       `json:"version"`
	HeadSHA  string    `json:"head_sha"`
	Verdict  string    `json:"verdict"`
	Findings []finding `json:"findings"`
}

var errVerdict = errors.New("invalid independent review verdict")

// encoding/json accepts duplicate keys and case-insensitive field names.
// Validate the exact key set at each object before decoding typed values.
func exactObject(raw []byte, keys ...string) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return errVerdict
	}
	seen := map[string]bool{}
	for dec.More() {
		k, err := dec.Token()
		key, ok := k.(string)
		if err != nil || !ok || seen[key] || !slices.Contains(keys, key) {
			return errVerdict
		}
		seen[key] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil || string(value) == "null" {
			return errVerdict
		}
	}
	if len(seen) != len(keys) {
		return errVerdict
	}
	return nil
}
func parseVerdict(raw, head string) (reviewVerdict, error) {
	var v reviewVerdict
	b := []byte(raw)
	if len(b) > 65536 || !utf8.Valid(b) || !worktree.ValidBaseSHA(head) || exactObject(b, "version", "head_sha", "verdict", "findings") != nil || json.Unmarshal(b, &v) != nil || v.HeadSHA != head || v.Version != 1 || len(v.Findings) > 50 {
		return v, errVerdict
	}
	var wire struct {
		Findings []json.RawMessage `json:"findings"`
	}
	if json.Unmarshal(b, &wire) != nil {
		return v, errVerdict
	}
	blocking := false
	for i, f := range v.Findings {
		if exactObject(wire.Findings[i], "severity", "path", "line", "summary") != nil || f.Line < 1 || strings.TrimSpace(f.Summary) == "" || len(f.Summary) > 2048 || f.Path == "" || path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path || strings.HasPrefix(f.Path, "..") || strings.ContainsAny(f.Path, "\\\x00") {
			return v, errVerdict
		}
		switch f.Severity {
		case "blocking":
			blocking = true
		case "warning", "info", "suggestion":
		default:
			return v, errVerdict
		}
	}
	switch v.Verdict {
	case "pass":
		if blocking {
			return v, errVerdict
		}
	case "changes_requested":
		if !blocking {
			return v, errVerdict
		}
	case "blocked":
	default:
		return v, errVerdict
	}
	return v, nil
}

var presetName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type workflow struct {
	Version      int      `yaml:"version" json:"version"`
	Name         string   `yaml:"name" json:"name"`
	Stages       []string `yaml:"stages" json:"stages"`
	MaxFixRounds int      `yaml:"max_fix_rounds" json:"max_fix_rounds"`
}

func golden(rounds int) workflow {
	return workflow{1, "verified-change", []string{"implement", "check_cmd", "independent_review", "conflict_radar", "ready_to_land"}, rounds}
}
func compileWorkflow(raw string) (workflow, error) {
	var w workflow
	w.MaxFixRounds = 2
	invalid := errors.New("invalid repository pipeline")
	if len(raw) > 32768 {
		return w, invalid
	}
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var root yaml.Node
	if dec.Decode(&root) != nil || dec.Decode(new(yaml.Node)) != io.EOF {
		return w, invalid
	}
	var safe func(*yaml.Node, int) bool
	safe = func(n *yaml.Node, depth int) bool {
		if depth > 3 || n.Anchor != "" || n.Alias != nil || n.Style&yaml.TaggedStyle != 0 || n.Tag == "!!merge" || n.Tag == "!!null" {
			return false
		}
		for _, c := range n.Content {
			if !safe(c, depth+1) {
				return false
			}
		}
		return true
	}
	if !safe(&root, 0) {
		return w, invalid
	}
	dec = yaml.NewDecoder(strings.NewReader(raw))
	dec.KnownFields(true)
	if dec.Decode(&w) != nil || w.Version != 1 || !presetName.MatchString(w.Name) || w.MaxFixRounds < 0 || w.MaxFixRounds > 5 {
		return w, invalid
	}
	stages := w.Stages
	n := len(stages)
	g := golden(2)
	if n < 5 || n > 7 || !slices.Equal(stages[:2], g.Stages[:2]) || !slices.Equal(stages[n-2:], g.Stages[3:]) {
		return w, invalid
	}
	for _, s := range stages[2 : n-2] {
		if s != "independent_review" {
			return w, invalid
		}
	}
	return w, nil
}

// Resolve grouped effort variants against the same catalog that drives the
// local CLI. A driver name alone never establishes a model family.
func (o *Orchestrator) runtimeDigest(s pipelineSpec) (string, error) {
	models := [2]string{s.Writer.Model, s.Reviewer.Model}
	if o.cachedDrivers != nil {
		drivers := o.cachedDrivers()
		for i, r := range []ComparisonRuntime{s.Writer, s.Reviewer} {
			found := false
			for _, d := range drivers {
				if d.ID != r.Driver || !d.Available {
					continue
				}
				if r.Driver == "claude" && config.VersionedClaudeModel(r.Model) {
					found = true
					break
				}
				// CachedDrivers intentionally avoids discovery. A cache miss at
				// startup must never revoke a previously issued certificate.
				if d.CatalogCold && !slices.ContainsFunc(d.Models, func(m config.ModelOption) bool { return m.MatchesID(r.Model) }) {
					if o.listedModels != nil {
						o.listedModels(d.ID)
						for _, fresh := range o.cachedDrivers() {
							if fresh.ID == d.ID {
								d = fresh
								break
							}
						}
					}
					if !d.Available {
						return "", ErrDriverUnavailable
					}
					if d.CatalogCold {
						return "", errTaskDeferred
					}
				}
				for _, m := range d.Models {
					if !m.MatchesID(r.Model) {
						continue
					}
					if found {
						return "", errTaskEvidence
					}
					found = true
					if variant := m.EffortModels[r.Effort]; r.Driver == "agy" && variant != "" {
						models[i] = variant
					}
				}
			}
			configured, known := strictFamily(r.Model)
			actual, resolved := strictFamily(models[i])
			if !found || !known || !resolved || actual != configured {
				return "", fmt.Errorf("%w: pipeline requires two available catalog models with resolved families", model.ErrTaskInvalid)
			}
		}
	}
	return digest(string(receipt(models))), nil
}
