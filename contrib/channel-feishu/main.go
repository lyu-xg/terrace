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
	"sync"
	"syscall"
	"time"
)

type config struct {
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
	p := &feishu{domain: domain, app: cfg.app, secret: secret, bot: cfg.bot, tenant: cfg.tenant, http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: noRedirect}}
	a := adapter{dmTopicWindow: cfg.dmTopicWindow, replyFormat: cfg.replyFormat, s: s, c: channelClient(cfg.socket, token), p: p, failureText: cfg.failureText, failureCommand: cfg.failureCommand}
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

func main() {
	var c config
	flag.StringVar(&c.socket, "channel-uds", "", "dedicated Terrace channel socket")
	flag.StringVar(&c.tokenFile, "token-file", "", "0600 channel bearer token file")
	flag.StringVar(&c.secretFile, "app-secret-file", "", "0600 Feishu app secret file")
	flag.StringVar(&c.spool, "spool", "", "private adapter spool directory")
	flag.StringVar(&c.app, "app-id", "", "Feishu custom app ID")
	flag.StringVar(&c.bot, "bot-open-id", "", "bot open ID used in mentions")
	flag.StringVar(&c.tenant, "tenant-key", "", "bot tenant key for comparing sender facts")
	flag.DurationVar(&c.debounce, "debounce", 750*time.Millisecond, "merge messages arriving within this interval")
	flag.DurationVar(&c.dmTopicWindow, "dm-topic-window", 60*time.Second, "reuse a direct per_topic root across batches for this long after each batch (0 disables)")
	flag.StringVar(&c.replyFormat, "reply-format", "post", "outgoing reply format (post or text)")
	flag.StringVar(&c.failureText, "failure-text", "The request could not be completed.", "turn failure notice (empty for silence)")
	flag.StringVar(&c.failureCommand, "failure-command", "", "operator executable to receive failed turn metadata as JSON on stdin")
	flag.StringVar(&c.deadCommand, "dead-command", "", "operator executable to receive dead delivery metadata as JSON on stdin")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, c, feishuDomain); err != nil {
		log.Fatal(err)
	}
}
