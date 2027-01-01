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
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/execrun"
	"github.com/lyu-xg/terrace/internal/model"
)

const channelUsage = `Usage: terrace channel <command> [flags]

  send       Queue a proactive message to an existing channel binding
  record     Mirror an external message without sending it
  list       List bindings and discovered chats (--project ID, --json)
  bind       Bind a conversation to a project Coordinator
  configure  Change routing, outbound mode, owners or execution policy
  alerts     List or acknowledge internal failure alerts (operator socket)
  disable    Disable a binding
  autobind   Set, show or disable a per-adapter direct-chat policy (operator socket)
  apply      Apply a JSON binding plan atomically (-f FILE, --dry-run)

Use --server SOCKET or set TERRACE_SERVER to a local Web or operator Unix socket.
Run "terrace channel <command> --help" for flags and required IDs.
`

func runChannel(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := io.WriteString(stdout, channelUsage)
		return err
	}
	cmd := args[0]
	if cmd == "autobind" {
		return runAutoBind(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("terrace channel "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var entry model.ChannelBindEntry
	var out model.ChannelOutboundInput
	var bindingID, file, owners, outboundMode, ack string
	var unacked bool
	var execPolicy json.RawMessage
	var asJSON, dryRun bool
	socket := fs.String("server", os.Getenv("TERRACE_SERVER"), "Local Unix socket path or unix:///path (default TERRACE_SERVER)")
	switch cmd {
	case "send", "record":
		fs.StringVar(&out.AdapterID, "adapter", "", "Adapter ID")
		fs.StringVar(&out.ConversationID, "conversation", "", "Conversation ID (with --adapter)")
		fs.StringVar(&out.BindingID, "binding", "", "Binding ID")
		fs.StringVar(&out.ThreadID, "thread", "", "Bound Coordinator thread ID")
		fs.StringVar(&out.TopicID, "topic-id", "", "Platform topic ID")
		fs.StringVar(&out.RootID, "root-id", "", "Platform root message ID")
		fs.StringVar(&out.Content, "text", "", "Message content (required)")
		fs.StringVar(&out.ContentKind, "content-kind", "text", "text, markdown, card, image, file or mixed")
		fs.StringVar(&out.SourceLabel, "source-label", "", "Display name of sender")
		fs.StringVar(&out.ThreadContext, "thread-context", "", "Internal context for the receiving thread (up to 32 KiB)")
		if cmd == "send" {
			fs.BoolVar(&out.OpenTopic, "new-topic", false, "Open a new topic Coordinator for this post")
		}
		if cmd == "record" {
			fs.Func("platform-message-id", "Platform message ID (repeatable)", func(id string) error { out.PlatformMessageIDs = append(out.PlatformMessageIDs, id); return nil })
			fs.StringVar(&out.SentAt, "sent-at", "", "Original send time (RFC3339)")
		}
		fs.StringVar(&out.IdempotencyKey, "idempotency-key", "", "Stable retry key scoped to this binding")
		fs.BoolVar(&asJSON, "json", false, "Print machine-readable JSON")
	case "list", "bind", "configure", "disable", "alerts":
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
	if cmd == "configure" {
		fs.Func("outbound-mode", "Outbound mode: explicit or legacy (root operator socket)", func(value string) error {
			if value != "explicit" && value != "legacy" {
				return errors.New("expected explicit or legacy")
			}
			outboundMode = value
			return nil
		})
		fs.Func("exec-policy", "Execution policy JSON object or null to clear (root operator socket)", func(raw string) error {
			execPolicy = json.RawMessage(raw)
			return nil
		})
	}
	if cmd == "alerts" {
		fs.BoolVar(&unacked, "unacked", false, "List only unacknowledged alerts")
		fs.StringVar(&ack, "ack", "", "Acknowledge this alert ID")
	}
	if cmd == "configure" || cmd == "disable" {
		fs.StringVar(&bindingID, "binding", "", "Existing binding ID (required)")
	}
	if cmd == "bind" || cmd == "configure" {
		fs.StringVar(&entry.TopicMode, "topic-mode", "", "Topic routing: shared, per_topic or on_reply (new bindings default to shared)")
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
	if cmd == "send" || cmd == "record" {
		if !utf8.ValidString(out.ThreadContext) {
			return errors.New("--thread-context must be UTF-8")
		}
		if strings.TrimSpace(out.Content) == "" {
			return errors.New("--text is required")
		}
		if out.BindingID == "" && out.ThreadID == "" && (out.AdapterID == "" || out.ConversationID == "") {
			return errors.New("specify --binding, --thread or --adapter and --conversation")
		}
		if cmd == "record" && len(out.PlatformMessageIDs) == 0 && out.IdempotencyKey == "" {
			return errors.New("record requires --platform-message-id or --idempotency-key")
		}
	} else if cmd != "list" && cmd != "apply" && entry.ProjectID == "" {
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
	case "send", "record":
		perform := client.RecordChannelOutbound
		if cmd == "send" {
			perform = client.SendChannelOutbound
		}
		result, err := perform(ctx, out)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(stdout).Encode(result)
		}
		fields := []string{result.Status, result.ThreadID, result.MessageID}
		if result.OutboxID != "" {
			fields = append(fields, result.OutboxID)
		}
		_, err = fmt.Fprintln(stdout, strings.Join(fields, " "))
		return err
	case "alerts":
		if unacked && ack != "" {
			return errors.New("--ack and --unacked are mutually exclusive")
		}
		alerts, err := client.ChannelAlerts(ctx, entry.ProjectID, unacked, ack)
		if err != nil || ack != "" {
			return err
		}
		return json.NewEncoder(stdout).Encode(alerts)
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
		// Validate after flag parsing so diagnostics never include the flag value.
		if execPolicy != nil {
			var policy model.ExecutionPolicy
			if json.Unmarshal(execPolicy, &policy) != nil {
				return errors.New("invalid execution policy")
			}
		}
		patch := map[string]any{}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "outbound-mode":
				patch["outbound_mode"] = outboundMode
			case "exec-policy":
				patch["exec_policy"] = execPolicy
			case "topic-mode":
				patch["topic_mode"] = entry.TopicMode
			case "running-mode":
				patch["running_mode"] = entry.RunningMode
			case "owner-ids":
				patch["owner_ids"] = append([]string{}, entry.OwnerIDs...)
			}
		})
		if len(patch) == 0 {
			return errors.New("configure requires --outbound-mode, --topic-mode, --running-mode, --owner-ids or --exec-policy")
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

func runAutoBind(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("autobind requires set, show or disable")
	}
	fs := flag.NewFlagSet("terrace channel autobind "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("server", os.Getenv("TERRACE_SERVER"), "Operator Unix socket")
	adapter := fs.String("adapter", "", "Adapter ID (required)")
	var p model.AutoBindPolicy
	var owners, tenants string
	var method string
	switch args[0] {
	case "set":
		method = "PUT"
		fs.StringVar(&p.OutboundMode, "outbound-mode", "", "Outbound mode: default or explicit")
		fs.Func("exec-policy", "Execution policy JSON object or @path", func(value string) error {
			var err error
			if strings.HasPrefix(value, "@") {
				value, err = readPolicyFile(value[1:])
				if err != nil {
					return err
				}
			}
			p.ExecPolicy, err = parseExecutionPolicy(value)
			return err
		})
		fs.StringVar(&p.TemplateProject, "template-project", "", "Template project ID (required)")
		fs.StringVar(&p.Name, "name", "dm:{conversation_id}", "Project name template")
		fs.StringVar(&owners, "owners", "", "Comma-separated fixed owner IDs")
		fs.StringVar(&tenants, "tenant-keys", "", "Comma-separated allowed tenant keys (required)")
		fs.IntVar(&p.HourlyLimit, "hourly-limit", 20, "Maximum new projects per rolling hour")
		fs.StringVar(&p.TopicMode, "topic-mode", "shared", "Topic routing for auto-bound chats: shared, per_topic or on_reply")
		fs.StringVar(&p.RunningMode, "running-mode", "queue", "Running turns for auto-bound chats: queue or steer")
		fs.BoolVar(&p.ResetSession, "reset-session", false, "Allow a required session reset when reusing a project")
	case "show":
		method = "GET"
	case "disable":
		method = "DELETE"
	default:
		return fmt.Errorf("unknown autobind command %q", args[0])
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *adapter == "" || fs.NArg() != 0 {
		return errors.New("expected --adapter and no positional arguments")
	}
	var policy *model.AutoBindPolicy
	if method == "PUT" {
		if p.TemplateProject == "" || tenants == "" {
			return errors.New("set requires --template-project and --tenant-keys")
		}
		split := func(raw string) []string {
			ids := []string{}
			if raw != "" {
				for id := range strings.SplitSeq(raw, ",") {
					ids = append(ids, strings.TrimSpace(id))
				}
			}
			return ids
		}
		p.TenantKeys = split(tenants)
		p.OwnerIDs = split(owners)
		policy = &p
	}
	client, err := execrun.NewChannelClient(*socket)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	result, err := client.AutoBind(ctx, *adapter, method, policy)
	if err == nil && method == "GET" {
		err = json.NewEncoder(stdout).Encode(result)
	}
	return err
}
