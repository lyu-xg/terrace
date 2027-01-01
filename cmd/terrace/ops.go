package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/usage"
)

func runOps(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, `Usage: terrace ops hygiene-report [--json] [--project ID] [--titles] [--keys] [--operator-uds PATH]
       terrace ops bridge pair --name NAME --mode runner|agent [--ephemeral] [--operator-uds PATH]
       terrace ops bridge list|revoke [BRIDGE_ID] [--operator-uds PATH]
       terrace ops bridge configure BRIDGE_ID [--allow-unrestricted[=true|false]] [--max-turns N] [--project-allowlist IDS] [--json] [--operator-uds PATH]
       terrace ops project exec-policy PROJECT_ID [--json JSON | --file PATH | --clear] [--operator-uds PATH]
       terrace ops roi-report [--server SOCKET] [--window 7d] [--json]
       terrace ops resolve-done [--dry-run|--apply] [--project ID] [--older-than 7d] [--json] [--operator-uds PATH]
       terrace ops resolve-stale-topics [--dry-run|--apply] [--project ID] [--older-than 7d] [--json] [--operator-uds PATH]
       terrace ops retention [--dry-run|--apply] [--compact] [--rotate-backups] [--vacuum] [--json] [--operator-uds PATH]`)
		return err
	}
	if len(args) >= 2 && (args[0] == "bridge" && args[1] == "configure" || args[0] == "project" && args[1] == "exec-policy") {
		return runPolicyOps(args, stdout, stderr)
	}
	var bridgeAction, bridgeID, bridgeName, bridgeMode string
	var ephemeral bool
	if args[0] == "bridge" {
		if len(args) < 2 {
			return errors.New("expected bridge pair, list, configure or revoke")
		}
		bridgeAction = args[1]
		args = append([]string{"bridge"}, args[2:]...)
		if bridgeAction == "revoke" && len(args) > 1 && !strings.HasPrefix(args[1], "-") {
			bridgeID = args[1]
			args = append([]string{"bridge"}, args[2:]...)
		}
	}
	topics := args[0] == "resolve-stale-topics"
	resolve := args[0] == "resolve-done" || topics
	retention := args[0] == "retention"
	roi := args[0] == "roi-report"
	if bridgeAction == "" && args[0] != "hygiene-report" && !resolve && !retention && !roi {
		return fmt.Errorf("unknown ops command %q", args[0])
	}
	fs := flag.NewFlagSet("terrace ops "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	socketFlag := "operator-uds"
	if roi {
		socketFlag = "server"
	}
	socket := fs.String(socketFlag, os.Getenv("TERRACE_OPERATOR_UDS"), "Root-only Unix socket path (default TERRACE_OPERATOR_UDS)")
	asJSON := fs.Bool("json", false, "Print compact JSON")
	var project, older, window string
	var titles, keys, dry, apply, compact, rotate, vacuum bool
	if bridgeAction == "" && !retention && !roi {
		fs.StringVar(&project, "project", "", "Limit to one project ID")
	}
	if roi {
		fs.StringVar(&window, "window", "7d", "Usage window (today, 7d, 30d, all)")
	} else if resolve {
		fs.BoolVar(&dry, "dry-run", false, "Preview only (default)")
		fs.BoolVar(&apply, "apply", false, "Resolve eligible threads")
		fs.StringVar(&older, "older-than", "", "Override cooldown in whole days, e.g. 7d")
	} else if retention {
		fs.BoolVar(&dry, "dry-run", false, "Preview retention without writing (default)")
		fs.BoolVar(&apply, "apply", false, "Run the selected actions")
		fs.BoolVar(&compact, "compact", false, "Compact old tool details")
		fs.BoolVar(&rotate, "rotate-backups", false, "Rotate managed backups")
		fs.BoolVar(&vacuum, "vacuum", false, "Back up and VACUUM an idle database")
	} else {
		fs.BoolVar(&titles, "titles", false, "Include project and thread titles")
		fs.BoolVar(&keys, "keys", false, "Include live memory keys (up to 120 characters)")
	}
	if bridgeAction == "pair" {
		fs.StringVar(&bridgeName, "name", "", "Bridge name")
		fs.StringVar(&bridgeMode, "mode", "runner", "runner or agent")
		fs.BoolVar(&ephemeral, "ephemeral", false, "Pair a temporary bridge")
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if bridgeAction == "revoke" && bridgeID == "" && fs.NArg() == 1 {
		bridgeID = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if !filepath.IsAbs(*socket) {
		return fmt.Errorf("set --%s or TERRACE_OPERATOR_UDS to an absolute Unix socket path", socketFlag)
	}
	q := url.Values{}
	if roi {
		if _, ok := usage.Window(window).Bounds(time.Now()); !ok {
			return errors.New("--window must be today, 7d, 30d, or all")
		}
		q.Set("window", window)
	}
	body := map[string]any{"apply": apply}
	if dry && apply {
		return errors.New("--dry-run and --apply are mutually exclusive")
	}
	var invalid error
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "project" {
			id := strings.TrimSpace(project)
			if id == "" {
				invalid = errors.New("missing project ID")
			}
			q.Set("project", id)
			body["project_id"] = id
		}
		if f.Name == "older-than" {
			days, err := strconv.Atoi(strings.TrimSuffix(older, "d"))
			if err != nil || !strings.HasSuffix(older, "d") || days < 1 || days > 3650 {
				invalid = errors.New("--older-than must be 1d to 3650d")
			}
			body["older_than_days"] = days
		}
	})
	if invalid != nil {
		return invalid
	}
	if titles {
		q.Set("titles", "1")
	}
	if keys {
		q.Set("keys", "1")
	}
	client := operatorClient(*socket)
	var res *http.Response
	if bridgeAction != "" {
		return bridgeOps(client, stdout, bridgeAction, bridgeID, bridgeName, bridgeMode, ephemeral)
	}
	var err error
	if roi {
		res, err = client.Get("http://unix/ops/usage/efficiency?" + q.Encode())
	} else if resolve {
		data, errMarshal := json.Marshal(body)
		if errMarshal != nil {
			return errMarshal
		}
		res, err = client.Post("http://unix/ops/hygiene/"+args[0], "application/json", bytes.NewReader(data))
	} else if retention {
		if apply && !(compact || rotate || vacuum) {
			return errors.New("--apply requires an action")
		}
		client.Timeout = 30 * time.Minute
		body, _ := json.Marshal(map[string]bool{"apply": apply, "compact": compact, "rotate_backups": rotate, "vacuum": vacuum})
		res, err = client.Post("http://unix/ops/hygiene/retention", "application/json", bytes.NewReader(body))
	} else {
		res, err = client.Get("http://unix/ops/hygiene/report?" + q.Encode())
	}
	if err != nil {
		return fmt.Errorf("operator socket (requires root): %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return operatorResponseError("operator report", res)
	}
	if roi && !*asJSON {
		var report usage.EfficiencyReport
		if err := json.NewDecoder(res.Body).Decode(&report); err != nil {
			return err
		}
		return printEfficiency(stdout, report)
	}
	var report any = &model.HygieneReport{}
	if resolve {
		report = &model.DoneWorkerReport{}
		if topics {
			report = &model.StaleTopicReport{}
		}
	} else if retention || roi {
		report = new(json.RawMessage)
	}
	if err := json.NewDecoder(res.Body).Decode(report); err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	if !*asJSON {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(report)
}

func printEfficiency(out io.Writer, report usage.EfficiencyReport) error {
	e := report.Efficiency
	w := e.Workers
	completed := w.Resolved + w.Done
	percent := func(rate float64, available bool) string {
		if !available {
			return "—"
		}
		return fmt.Sprintf("%.1f%%", 100*rate)
	}
	avg := "—"
	if completed > 0 && w.AvgTokensPerCompletedWorker > 0 {
		avg = fmt.Sprintf("%.1f", w.AvgTokensPerCompletedWorker)
	}
	t := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(t, "Efficiency & Outcomes (%s)\n", report.Window)
	fmt.Fprintf(t, "Turns\t%d completed, %d failed or interrupted, %d fallback switches\n", e.CompletedTurns, e.FailedTurns, e.FallbackSwitches)
	fmt.Fprintf(t, "Tokens\t%d total, %d wasted (%s)\n", e.TotalTokens, e.WastedTokens, percent(e.WasteRatio, e.TotalTokens > 0))
	fmt.Fprintf(t, "Workers\t%d resolved, %d done, %d failed, %d cancelled, %d active\n", w.Resolved, w.Done, w.Failed, w.Cancelled, w.Active)
	fmt.Fprintf(t, "Completion\t%s of terminal workers, %s tokens per completed worker\n", percent(w.CompletionRate, completed+w.Failed+w.Cancelled > 0), avg)
	if len(e.ByModel) > 0 {
		fmt.Fprintln(t, "\nDRIVER\tMODEL\tDONE\tFAILED\tPASS RATE\tTOKENS\tAVG/TURN\tWASTED")
		for _, m := range e.ByModel {
			fmt.Fprintf(t, "%q\t%q\t%d\t%d\t%s\t", m.Driver, m.Model, m.CompletedTurns, m.FailedTurns,
				percent(m.PassRate, m.CompletedTurns+m.FailedTurns > 0))
			if m.TotalTokens == 0 {
				fmt.Fprintln(t, "—\t—\t—")
			} else {
				fmt.Fprintf(t, "%d\t%.1f\t%d\n", m.TotalTokens, m.AvgTokensPerTurn, m.WastedTokens)
			}
		}
	}
	return t.Flush()
}

func bridgeOps(client *http.Client, out io.Writer, action, id, name, mode string, ephemeral bool) error {
	const endpoint = "http://unix/ops/bridges"
	var res *http.Response
	var err error
	switch action {
	case "list":
		res, err = client.Get(endpoint)
	case "pair":
		if strings.TrimSpace(name) == "" || mode != "runner" && mode != "agent" {
			return errors.New("specify --name and --mode runner|agent")
		}
		data, _ := json.Marshal(model.BridgePairing{Name: name, AllowedMode: mode, Ephemeral: ephemeral})
		res, err = client.Post(endpoint+"/pairings", "application/json", bytes.NewReader(data))
	case "revoke":
		if !strings.HasPrefix(id, "brg_") || strings.ContainsAny(id, "/?#") {
			return errors.New("expected bridge ID")
		}
		res, err = client.Post(endpoint+"/"+url.PathEscape(id)+"/revoke", "application/json", nil)
	default:
		return errors.New("expected bridge pair, list, configure or revoke")
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("bridge %s: %s", action, res.Status)
	}
	if action == "pair" {
		var v struct {
			Ticket string `json:"ticket"`
		}
		if err = json.NewDecoder(res.Body).Decode(&v); err != nil {
			return err
		}
		if v.Ticket == "" {
			return errors.New("empty bridge ticket")
		}
		_, err = fmt.Fprintln(out, v.Ticket)
	} else {
		_, err = io.Copy(out, res.Body)
	}
	return err
}

func operatorClient(socket string) *http.Client {
	// Never consult HTTP_PROXY, follow redirects, or fall back to the Web API.
	return &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func operatorResponseError(action string, res *http.Response) error {
	var body struct {
		Detail string `json:"detail"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&body); err == nil && body.Detail != "" {
		return fmt.Errorf("%s: %s: %s", action, res.Status, body.Detail)
	}
	return fmt.Errorf("%s: %s", action, res.Status)
}

func readPolicyFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	return string(data), err
}

func parseExecutionPolicy(raw string) (*model.ExecutionPolicy, error) {
	var policy model.ExecutionPolicy
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") || json.Unmarshal([]byte(raw), &policy) != nil {
		return nil, errors.New("invalid exec_policy JSON object")
	}
	return policy.Normalize()
}

func runPolicyOps(args []string, out, stderr io.Writer) error {
	resource := args[0] + "s"
	bridge := args[0] == "bridge"
	fs := flag.NewFlagSet("terrace ops "+strings.Join(args[:2], " "), flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("operator-uds", os.Getenv("TERRACE_OPERATOR_UDS"), "Root-only Unix socket path")
	fs.StringVar(socket, "socket", *socket, "Operator Unix socket path")
	var raw, file string
	var asJSON, clear bool
	fields := map[string]any{}
	if bridge {
		fs.BoolVar(&asJSON, "json", false, "Print JSON")
		fs.BoolFunc("allow-unrestricted", "Allow unrestricted execution", func(v string) error {
			b, err := strconv.ParseBool(v)
			fields["allow_unrestricted"] = b
			return err
		})
		fs.Func("max-turns", "Maximum concurrent turns (0 clears)", func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return errors.New("expected non-negative max-turns")
			}
			fields["max_turns"] = n
			return nil
		})
		var ids []string
		fs.Func("project-allowlist", "Repeat or comma-separate project IDs (empty clears)", func(v string) error {
			if v == "" {
				ids = []string{}
			} else {
				for id := range strings.SplitSeq(v, ",") {
					id = strings.TrimSpace(id)
					if id == "" {
						return errors.New("empty project ID")
					}
					ids = append(ids, id)
				}
			}
			fields["project_allowlist"] = ids
			return nil
		})
	} else {
		fs.StringVar(&raw, "json", "", "Execution policy JSON object")
		fs.Func("file", "Execution policy JSON file", func(path string) error {
			if path == "" {
				return errors.New("--file requires a non-empty path")
			}
			file = path
			return nil
		})
		fs.BoolVar(&clear, "clear", false, "Clear execution policy")
	}
	args = args[2:]
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
		return errors.New("expected a single ID")
	}
	if !filepath.IsAbs(*socket) {
		return errors.New("set --operator-uds or TERRACE_OPERATOR_UDS to an absolute Unix socket path")
	}
	var body map[string]any
	if bridge && len(fields) > 0 {
		body = map[string]any{"policy": fields}
	}
	if !bridge {
		writes := 0
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "json" || f.Name == "file" || f.Name == "clear" && clear {
				writes++
			}
		})
		if writes > 1 {
			return errors.New("choose only one of --json, --file or --clear")
		}
		if writes == 1 {
			var policy *model.ExecutionPolicy
			if !clear {
				var err error
				if file != "" {
					raw, err = readPolicyFile(file)
					if err != nil {
						return err
					}
				}
				policy, err = parseExecutionPolicy(raw)
				if err != nil {
					return err
				}
			}
			body = map[string]any{"exec_policy": policy}
		}
	}
	method := http.MethodGet
	var buf bytes.Buffer
	if body != nil {
		method = http.MethodPatch
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, "http://unix/ops/"+resource+"/"+url.PathEscape(id), &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := operatorClient(*socket).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return operatorResponseError("policy request", res)
	}
	var result struct {
		Bridge  *model.AgentBridge `json:"bridge"`
		Project *model.Project     `json:"project"`
	}
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		return err
	}
	if bridge && result.Bridge != nil {
		if asJSON {
			return json.NewEncoder(out).Encode(result.Bridge)
		}
		p := result.Bridge.Policy
		_, err = fmt.Fprintf(out, "allow_unrestricted=%t max_turns=%d project_allowlist=%s\n", p.AllowUnrestricted, p.MaxTurns, strings.Join(p.ProjectAllowlist, ","))
		return err
	}
	if !bridge && result.Project != nil {
		return json.NewEncoder(out).Encode(result.Project.ExecPolicy)
	}
	return errors.New("missing policy response")
}
