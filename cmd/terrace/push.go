package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/notify"
	"github.com/lyu-xg/terrace/internal/webpush"
)

// defaultVAPIDSubject identifies the software when the instance has no
// public https origin to name as its contact.
const defaultVAPIDSubject = "https://github.com/lyu-xg/terrace"

// newPushService loads or creates the instance's VAPID key under the data
// directory (mode 0600) and returns the notification service.
func newPushService(cfg *config.Config, store *db.Database) (*notify.Service, error) {
	subject := strings.TrimSpace(os.Getenv("TERRACE_VAPID_SUBJECT"))
	if subject == "" {
		subject = defaultVAPIDSubject
		if strings.HasPrefix(cfg.ExpectedOrigin, "https://") {
			subject = cfg.ExpectedOrigin
		}
	}
	vapid, err := webpush.LoadOrCreateVAPID(filepath.Join(cfg.DataDir, "webpush", "vapid_private.pem"), subject)
	if err != nil {
		return nil, err
	}
	client := webpush.NewClient(vapid)
	// Testing only: extra push-service hosts, such as a loopback fake.
	for _, host := range strings.Split(os.Getenv("TERRACE_PUSH_EXTRA_HOSTS"), ",") {
		if host = strings.TrimSpace(host); host != "" {
			client.ExtraHosts = append(client.ExtraHosts, host)
		}
	}
	return notify.New(notify.Options{Store: store, Sender: client, PublicKey: vapid.PublicKey(),
		OwnerSubject: strings.TrimSpace(os.Getenv("TERRACE_OWNER_SUBJECT"))}), nil
}
