package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

type groupFilter map[string]bool

func (g groupFilter) allows(chatID string) bool {
	return g["*"] || g[chatID]
}

var groupID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (g *groupFilter) set(raw string) error {
	raw = strings.TrimSpace(raw)
	groups := groupFilter{}
	for part := range strings.SplitSeq(raw, ",") {
		id := strings.TrimSpace(part)
		if id == "" {
			continue
		}
		if raw != "*" && !groupID.MatchString(id) {
			return errors.New("expected * alone or comma-separated group chat IDs")
		}
		groups[id] = true
	}
	*g = groups
	return nil
}

type config struct {
	unmentionedGroups                        groupFilter
	scrubWindowsPaths                        bool
	replyFormat                              string
	socket, tokenFile, spool                 string
	app, bot, tenant, secretFile             string
	failureText, deadCommand, failureCommand string
	debounce, dmTopicWindow                  time.Duration
}

func run(ctx context.Context, cfg config, domain string) error {
	if cfg.dmTopicWindow < 0 {
		return errors.New("dm-topic-window must be nonnegative")
	}
	if cfg.replyFormat != "" && cfg.replyFormat != "post" && cfg.replyFormat != "text" {
		return errors.New("reply-format must be post or text")
	}
	if cfg.socket == "" || cfg.spool == "" || cfg.app == "" || cfg.bot == "" || cfg.tenant == "" || cfg.debounce < 0 {
		return errors.New("channel socket, spool, app ID, bot open ID, tenant key and nonnegative debounce are required")
	}
	token, err := readSecret(cfg.tokenFile)
	if err != nil {
		return fmt.Errorf("channel token: %w", err)
	}
	secret, err := readSecret(cfg.secretFile)
	if err != nil {
		return fmt.Errorf("app secret: %w", err)
	}
	s, err := openSpool(cfg.spool)
	if err != nil {
		return err
	}
	defer s.Close()
	s.unmentionedGroups = cfg.unmentionedGroups
	p := &feishu{domain: domain, app: cfg.app, secret: secret, bot: cfg.bot, tenant: cfg.tenant, http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: noRedirect}}
	a := adapter{
		scrubWindowsPaths: cfg.scrubWindowsPaths,
		dmTopicWindow:     cfg.dmTopicWindow,
		replyFormat:       cfg.replyFormat,
		s:                 s,
		c:                 channelClient(cfg.socket, token),
		p:                 p,
		failureText:       cfg.failureText,
		failureCommand:    cfg.failureCommand,
	}
	defer a.c.client.CloseIdleConnections()
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	loop := func(name string, delay time.Duration, fn func(context.Context) error) {
		defer wg.Done()
		for ctx.Err() == nil {
			next := delay
			if err := fn(ctx); err != nil && ctx.Err() == nil {
				log.Printf("%s: %v", name, err)
				next = 3 * time.Second
			}
			if !wait(ctx, next) {
				return
			}
		}
	}
	wg.Add(2)
	go loop("inbox", 250*time.Millisecond, func(ctx context.Context) error { return a.inbox(ctx, time.Now()) })
	go loop("outbox", 50*time.Millisecond, a.outbox)
	if cfg.failureCommand != "" {
		wg.Go(func() { pollNotices(ctx, noticeInterval, "turn failure", a.notifyFailure) })
	}
	if cfg.deadCommand != "" {
		wg.Go(func() { a.c.deadNotices(ctx, cfg.deadCommand, noticeInterval) })
	}
	err = p.listen(ctx, s, cfg.debounce)
	cancel()
	wg.Wait()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func (c *config) registerFlags(fs *flag.FlagSet) {
	fs.StringVar(&c.socket, "channel-uds", "", "dedicated Terrace channel socket")
	fs.StringVar(&c.tokenFile, "token-file", "", "0600 channel bearer token file")
	fs.StringVar(&c.secretFile, "app-secret-file", "", "0600 Feishu app secret file")
	fs.StringVar(&c.spool, "spool", "", "private adapter spool directory")
	fs.StringVar(&c.app, "app-id", "", "Feishu custom app ID")
	fs.StringVar(&c.bot, "bot-open-id", "", "bot open ID used in mentions")
	fs.StringVar(&c.tenant, "tenant-key", "", "bot tenant key for comparing sender facts")
	fs.Func("unmentioned-groups", "deliver unmentioned group messages (* or comma-separated chat IDs, default off)", c.unmentionedGroups.set)
	fs.DurationVar(&c.debounce, "debounce", 750*time.Millisecond, "merge messages arriving within this interval")
	fs.DurationVar(&c.dmTopicWindow, "dm-topic-window", 60*time.Second, "reuse a direct per_topic root across batches for this long after each batch (0 disables)")
	fs.BoolVar(&c.scrubWindowsPaths, "scrub-windows-paths", runtime.GOOS == "windows", "redact Windows drive-letter paths in outgoing messages (enabled by default on Windows)")
	fs.StringVar(&c.replyFormat, "reply-format", "post", "outgoing reply format (post or text)")
	fs.StringVar(&c.failureText, "failure-text", "The request could not be completed.", "turn failure notice (empty for silence)")
	fs.StringVar(&c.failureCommand, "failure-command", "", "operator executable to receive failed turn metadata as JSON on stdin")
	fs.StringVar(&c.deadCommand, "dead-command", "", "operator executable to receive dead delivery metadata as JSON on stdin")
}

func main() {
	var c config
	c.registerFlags(flag.CommandLine)
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, c, feishuDomain); err != nil {
		log.Fatal(err)
	}
}
