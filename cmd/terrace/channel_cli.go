package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/lyu-xg/terrace/internal/execrun"
	"github.com/lyu-xg/terrace/internal/model"
)

const channelUsage = `Usage: terrace channel <command> [flags]

  list       List bindings and discovered chats (--project ID, --json)
  bind       Bind a conversation to a project Coordinator
  configure  Change a binding's topic mode, running mode or owners
  disable    Disable a binding
  apply      Apply a JSON binding plan atomically (-f FILE, --dry-run)

Use --server SOCKET or set TERRACE_SERVER to the running server's Web Unix socket.
Run "terrace channel <command> --help" for flags and required IDs.
`

func runChannel(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := io.WriteString(stdout, channelUsage)
		return err
	}
	cmd := args[0]
	fs := flag.NewFlagSet("terrace channel "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var entry model.ChannelBindEntry
	var bindingID, file, owners string
	var asJSON, dryRun bool
	socket := fs.String("server", os.Getenv("TERRACE_SERVER"), "Web Unix socket path or unix:///path (default TERRACE_SERVER)")
	switch cmd {
	case "list", "bind", "configure", "disable":
		desc := "Project ID (required)"
		if cmd == "list" {
			desc = "Filter bindings by project ID (default all projects)"
		}
		fs.StringVar(&entry.ProjectID, "project", "", desc)
	case "apply":
		fs.StringVar(&file, "f", "", "JSON plan file (required)")
		fs.BoolVar(&dryRun, "dry-run", false, "Validate all entries and preview changes")
	default:
		return fmt.Errorf("unknown channel command %q", cmd)
	}
	if cmd == "bind" {
		fs.StringVar(&entry.AdapterID, "adapter", "", "Adapter ID (required)")
		fs.StringVar(&entry.ConversationID, "conversation", "", "Conversation ID (required)")
		fs.StringVar(&entry.ConversationKind, "kind", "", "Conversation kind: direct or group (required)")
		fs.StringVar(&entry.ThreadID, "thread", "", "Coordinator thread ID (default project Coordinator)")
		fs.BoolVar(&entry.ResetSession, "reset-session", false, "Confirm session reset for a thread with history")
	}
	if cmd == "configure" || cmd == "disable" {
		fs.StringVar(&bindingID, "binding", "", "Existing binding ID (required)")
	}
	if cmd == "bind" || cmd == "configure" {
		fs.StringVar(&entry.TopicMode, "topic-mode", "", "Topic routing: shared or per_topic (new bindings default to shared)")
		fs.StringVar(&entry.RunningMode, "running-mode", "", "Running turns: queue or steer (new bindings default to queue)")
		fs.StringVar(&owners, "owner-ids", "", "Comma-separated owner IDs (an empty value clears owners)")
	}
	if cmd == "list" || cmd == "apply" {
		fs.BoolVar(&asJSON, "json", false, "Print machine-readable JSON")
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
	if cmd != "list" && cmd != "apply" && entry.ProjectID == "" {
		return errors.New("--project is required")
	}
	if (cmd == "configure" || cmd == "disable") && bindingID == "" {
		return errors.New("--binding is required")
	}
	if cmd == "bind" && (entry.AdapterID == "" || entry.ConversationID == "" || entry.ConversationKind == "") {
		return errors.New("bind requires --adapter, --conversation and --kind")
	}
	if owners != "" {
		for id := range strings.SplitSeq(owners, ",") {
			id = strings.TrimSpace(id)
			if id == "" {
				return errors.New("empty ID in --owner-ids")
			}
			entry.OwnerIDs = append(entry.OwnerIDs, id)
		}
	}
	client, err := execrun.NewChannelClient(*socket)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch cmd {
	case "list":
		inv, err := client.Inventory(ctx, entry.ProjectID)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(stdout).Encode(inv)
		}
		return printChannelList(stdout, inv)
	case "bind":
		b, err := client.Bind(ctx, entry)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, b.ID)
		return err
	case "configure":
		patch := map[string]any{}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "topic-mode":
				patch["topic_mode"] = entry.TopicMode
			case "running-mode":
				patch["running_mode"] = entry.RunningMode
			case "owner-ids":
				patch["owner_ids"] = append([]string{}, entry.OwnerIDs...)
			}
		})
		if len(patch) == 0 {
			return errors.New("configure requires --topic-mode, --running-mode or --owner-ids")
		}
		return client.Configure(ctx, entry.ProjectID, bindingID, patch)
	case "disable":
		return client.Disable(ctx, entry.ProjectID, bindingID)
	default:
		entries, err := readChannelPlan(file)
		if err != nil {
			return err
		}
		results, applyErr := client.Apply(ctx, entries, dryRun)
		if len(results) > 0 {
			if asJSON {
				err = json.NewEncoder(stdout).Encode(results)
			} else {
				err = printChannelPlan(stdout, results)
			}
		}
		return errors.Join(applyErr, err)
	}
}

func readChannelPlan(path string) ([]model.ChannelBindEntry, error) {
	if path == "" {
		return nil, errors.New("apply requires -f FILE")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var plan struct {
		Bindings []model.ChannelBindEntry `json:"bindings"`
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&plan); err != nil {
		return nil, fmt.Errorf("read plan: %w", err)
	}
	if err := dec.Decode(&json.RawMessage{}); err != io.EOF {
		return nil, errors.New("expected one JSON plan object")
	}
	if len(plan.Bindings) == 0 {
		return nil, errors.New("plan requires at least one binding")
	}
	return plan.Bindings, nil
}

// Quote operator-visible values so an adapter-provided title or identifier
// cannot insert terminal control characters, columns or rows.
func printChannelList(w io.Writer, inv model.ChannelInventory) error {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(t, "STATUS\tPROJECT\tBINDING\tADAPTER\tCONVERSATION\tKIND\tTITLE\tLAST SEEN\tTHREAD")
	for _, b := range inv.Bindings {
		status := "bound"
		if b.DisabledAt != "" {
			status = "disabled"
		}
		fmt.Fprintf(t, "%s\t%q\t%q\t%q\t%q\t%s\t%q\t%s\t%q\n", status, b.ProjectID, b.ID, b.AdapterID, b.ConversationID, b.ConversationKind, b.ConversationTitle, b.LastSeen, b.ThreadID)
	}
	for _, c := range inv.Discoveries {
		fmt.Fprintf(t, "unbound\t-\t-\t%q\t%q\t%s\t%q\t%s\t-\n", c.AdapterID, c.ID, c.Kind, c.Title, c.LastSeen)
	}
	return t.Flush()
}

func printChannelPlan(w io.Writer, results []model.ChannelPlanResult) error {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(t, "ENTRY\tRESULT\tPROJECT\tBINDING\tADAPTER\tCONVERSATION\tKIND\tDISCOVERED KIND\tTHREAD\tTOPIC\tRUNNING\tOWNERS\tRESET SESSION\tERROR")
	for i, r := range results {
		b := r.Binding
		fmt.Fprintf(t, "%d\t%s\t%q\t%q\t%q\t%q\t%q\t%q\t%q\t%q\t%q\t%q\t%t\t%s\n", i+1, r.Status, b.ProjectID, b.ID, b.AdapterID, b.ConversationID, b.ConversationKind, r.DiscoveredKind, b.ThreadID, b.TopicMode, b.RunningMode, b.OwnerIDs, r.ResetSession, r.Error)
	}
	return t.Flush()
}
