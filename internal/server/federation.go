package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/federation"
	"github.com/lyu-xg/terrace/internal/model"
)

const federationPrefix = "/api/federation/v1/"

type Federation struct {
	cfg                    *config.Config
	store                  *db.Database
	identity               *federation.Identity
	publicURL, displayName string
	allowPrivate           bool
	challenges             sync.Map // local peer ID -> random challenge, only during the outbound accept
	newClient              func(*federation.Identity, model.FederationPeer) (*federation.Client, error)
	Inbound                InboundMessageHandler
}

// NewFederation runs once at exclusive database startup. Disabled instances
// never read a signing key or touch federation state.
func NewFederation(cfg *config.Config, store *db.Database) (*Federation, error) {
	if !cfg.FederationEnabled {
		return nil, nil
	}
	endpoint, err := federation.NormalizeEndpointURL(cfg.FederationPublicURL)
	if err != nil {
		return nil, fmt.Errorf("TERRACE_FEDERATION_PUBLIC_URL: %w", err)
	}
	if len(cfg.FederationDisplayName) > 1024 || !utf8.ValidString(cfg.FederationDisplayName) {
		return nil, errors.New("TERRACE_FEDERATION_DISPLAY_NAME must be UTF-8 and at most 1024 bytes")
	}
	identity, err := federation.LoadOrCreateIdentity(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if _, err = store.DiscardFederationPairing(""); err != nil {
		return nil, err
	}
	return &Federation{cfg: cfg, store: store, identity: identity, publicURL: endpoint, displayName: cfg.FederationDisplayName,
		allowPrivate: cfg.FederationAllowPrivateEndpoints, newClient: federation.NewClient}, nil
}

func (f *Federation) pruneNonces(now time.Time) {
	if _, err := f.store.PruneExpiredFederationNonces(now.Unix() - 600); err != nil {
		slog.Error("Federation nonce cleanup failed", "error", err)
	}
}

// StartNonceSweeper returns a synchronous stop function for use before DB close.
func (f *Federation) StartNonceSweeper() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		f.pruneNonces(time.Now())
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				f.pruneNonces(now)
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (f *Federation) post(ctx context.Context, p model.FederationPeer, route string, payload any) ([]byte, error) {
	p.AllowPrivateEndpoint = p.AllowPrivateEndpoint || f.allowPrivate
	client, err := f.newClient(f.identity, p)
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	_, data, err := client.PostSignedJSON(ctx, federationPrefix+route, body)
	return data, err
}

func (f *Federation) abandonPairing(id string) {
	discarded, err := f.store.DiscardFederationPairing(id)
	// The callback may have committed but the final signed ack was lost.
	// Revoke in that case so an already linked peer retains no authority.
	if err == nil && !discarded {
		err = f.store.RevokeFederationPeer(id, "pairing_failed", false)
	}
	if err != nil && !errors.Is(err, model.ErrFederationPeerNotFound) {
		slog.Error("Federation pairing cleanup failed", "error", err)
	}
}

func federationError(err error) error {
	switch {
	case errors.Is(err, model.ErrFederationPeerNotFound), errors.Is(err, model.ErrFederationLinkNotFound), errors.Is(err, model.ErrFederationExchangeNotFound):
		return notFound(err.Error())
	case errors.Is(err, model.ErrFederationConflict), errors.Is(err, model.ErrFederationInactive):
		return conflict(err.Error())
	case errors.Is(err, model.ErrFederationInviteInvalid), errors.Is(err, model.ErrFederationInvalid), errors.Is(err, model.ErrSVPPeer):
		return badRequest(err.Error())
	case errors.Is(err, model.ErrFederationReplay):
		return failure(401, "replay_detected")
	default:
		return err
	}
}
