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
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func runOps(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, "Usage: terrace ops hygiene-report [--json] [--project ID] [--titles] [--keys] [--operator-uds PATH]\n       terrace ops resolve-done [--dry-run|--apply] [--project ID] [--older-than 7d] [--json] [--operator-uds PATH]\n       terrace ops retention [--dry-run|--apply] [--compact] [--rotate-backups] [--vacuum] [--json] [--operator-uds PATH]")
		return err
	}
	resolve := args[0] == "resolve-done"
	retention := args[0] == "retention"
	if args[0] != "hygiene-report" && !resolve && !retention {
		return fmt.Errorf("unknown ops command %q", args[0])
	}
	fs := flag.NewFlagSet("terrace ops "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("operator-uds", os.Getenv("TERRACE_OPERATOR_UDS"), "Root-only Unix socket path (default TERRACE_OPERATOR_UDS)")
	asJSON := fs.Bool("json", false, "Print compact JSON")
	var project, older string
	var titles, keys, dry, apply, compact, rotate, vacuum bool
	if !retention {
		fs.StringVar(&project, "project", "", "Limit to one project ID")
	}
	if resolve {
		fs.BoolVar(&dry, "dry-run", false, "Preview only (default)")
		fs.BoolVar(&apply, "apply", false, "Resolve eligible done workers")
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
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if !filepath.IsAbs(*socket) {
		return errors.New("set --operator-uds or TERRACE_OPERATOR_UDS to an absolute Unix socket path")
	}
	q := url.Values{}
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
	// Never consult HTTP_PROXY, follow redirects, or fall back to the Web API.
	client := http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", *socket)
		},
		DisableKeepAlives: true,
	}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var res *http.Response
	var err error
	if resolve {
		data, errMarshal := json.Marshal(body)
		if errMarshal != nil {
			return errMarshal
		}
		res, err = client.Post("http://unix/ops/hygiene/resolve-done", "application/json", bytes.NewReader(data))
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
		var body struct {
			Detail string `json:"detail"`
		}
		if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&body); err == nil && body.Detail != "" {
			return fmt.Errorf("operator report: %s: %s", res.Status, body.Detail)
		}
		return fmt.Errorf("operator report: %s", res.Status)
	}
	var report any = &model.HygieneReport{}
	if resolve {
		report = &model.DoneWorkerReport{}
	} else if retention {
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
