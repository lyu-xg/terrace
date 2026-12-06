package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"time"
)

type deadNotice struct {
	OutboxID       string `json:"outbox_id"`
	ConversationID string `json:"conversation_id"`
	Kind           string `json:"kind"`
	Attempts       int    `json:"attempts"`
	LastError      string `json:"last_error"`
}

func (n deadNotice) notify(ctx context.Context, command string) error {
	if n.OutboxID == "" || n.ConversationID == "" || n.Attempts < 1 || (n.Kind != "reply" && n.Kind != "turn_failed") {
		return errors.New("invalid dead delivery notice")
	}
	return runNoticeCommand(ctx, command, n)
}

func runNoticeCommand(ctx context.Context, command string, notice any) error {
	payload, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command)
	cmd.Stdin = bytes.NewReader(append(payload, '\n'))
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

const noticeInterval = 5 * time.Second

// Commands run independently of delivery and wait a full interval after each attempt.
func pollNotices(ctx context.Context, interval time.Duration, label string, poll func(context.Context) error) {
	for ctx.Err() == nil {
		if err := poll(ctx); err != nil && ctx.Err() == nil {
			log.Printf("%s notice: %v", label, err)
		}
		if !wait(ctx, interval) {
			return
		}
	}
}

func (c *core) deadNotices(ctx context.Context, command string, interval time.Duration) {
	pollNotices(ctx, interval, "dead delivery", func(ctx context.Context) error {
		var result struct {
			Notice *deadNotice `json:"notice"`
		}
		// Only an explicit null means the core had no notice. A missing field
		// leaves an invalid notice and follows the protocol error path.
		result.Notice = &deadNotice{}
		if err := c.request(ctx, "POST", "outbox/dead/claim", nil, "", &result); err != nil || result.Notice == nil {
			return err
		}
		if err := result.Notice.notify(ctx, command); err != nil {
			return fmt.Errorf("dead-command for %s: %w", result.Notice.OutboxID, err)
		}
		return nil
	})
}
