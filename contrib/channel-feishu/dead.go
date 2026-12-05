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
	payload, _ := json.Marshal(n)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command)
	cmd.Stdin = bytes.NewReader(append(payload, '\n'))
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("dead-command for %s: %w", n.OutboxID, err)
	}
	return nil
}

// This worker runs independently of inbox and outbox delivery. It claims at
// most one notice per interval, even after a failed or slow command.
func (c *core) deadNotices(ctx context.Context, command string, interval time.Duration) {
	for ctx.Err() == nil {
		var result struct {
			Notice *deadNotice `json:"notice"`
		}
		// Only an explicit null means the core had no notice. A missing field
		// leaves an invalid notice and follows the protocol error path.
		result.Notice = &deadNotice{}
		err := c.request(ctx, "POST", "outbox/dead/claim", nil, "", &result)
		if err == nil && result.Notice != nil {
			err = result.Notice.notify(ctx, command)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("dead delivery notice: %v", err)
		}
		if !wait(ctx, interval) {
			return
		}
	}
}
