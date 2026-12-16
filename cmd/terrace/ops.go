package main

import (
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
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func runOps(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(stdout, "Usage: terrace ops hygiene-report [--json] [--project ID] [--titles] [--keys] [--operator-uds PATH]")
		return err
	}
	if args[0] != "hygiene-report" {
		return fmt.Errorf("unknown ops command %q", args[0])
	}
	fs := flag.NewFlagSet("terrace ops hygiene-report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("operator-uds", os.Getenv("TERRACE_OPERATOR_UDS"), "Root-only Unix socket path (default TERRACE_OPERATOR_UDS)")
	asJSON := fs.Bool("json", false, "Print compact JSON")
	project := fs.String("project", "", "Limit the report to one project ID")
	titles := fs.Bool("titles", false, "Include project and thread titles")
	keys := fs.Bool("keys", false, "Include live memory keys (up to 120 characters)")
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
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "project" {
			q.Set("project", strings.TrimSpace(*project))
		}
	})
	if *titles {
		q.Set("titles", "1")
	}
	if *keys {
		q.Set("keys", "1")
	}
	// Never consult HTTP_PROXY, follow redirects, or fall back to the Web API.
	client := http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", *socket)
		},
		DisableKeepAlives: true,
	}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get("http://unix/ops/hygiene/report?" + q.Encode())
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
	var report model.HygieneReport
	if err := json.NewDecoder(res.Body).Decode(&report); err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	if !*asJSON {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(report)
}
