package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"time"

	"github.com/lyu-xg/terrace/internal/evidence"
	"github.com/lyu-xg/terrace/internal/model"
)

func (c *client) uploadFile(t *localTurn, args json.RawMessage) (string, error) {
	var input struct {
		Path string `json:"path"`
	}
	if t.offer.AccessMode == model.AccessReadOnly {
		return "", errors.New("read-only workers cannot upload evidence")
	}
	if json.Unmarshal(args, &input) != nil || !validEvidenceName(filepath.Base(input.Path)) {
		return "", errors.New("invalid or sensitive evidence filename")
	}
	if c.Sandbox == "bwrap" && filepath.IsAbs(input.Path) {
		rel, err := filepath.Rel(sandboxWork, input.Path)
		if err != nil || !filepath.IsLocal(rel) {
			return "", errors.New("evidence path outside turn workspace")
		}
		input.Path = rel
	}
	data, err := evidence.Read(t.root, t.dir, input.Path)
	if err != nil {
		return "", err
	}
	s := c.active.Load()
	if s == nil {
		return "", errors.New("bridge disconnected before evidence upload")
	}
	ctx, cancel := context.WithTimeout(t.ctx, 2*time.Minute)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	req, err := http.NewRequestWithContext(ctx, "POST", s.url+"/bridge/v1/turns/"+t.offer.TurnID+"/evidence", bytes.NewReader(data))
	if err != nil {
		return "", errors.New("invalid evidence endpoint")
	}
	req.Header = headers()
	req.Header.Set("X-Terrace-Bridge-ID", s.ID)
	req.Header.Set("Authorization", "Bearer "+s.welcome.Token)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Terrace-Evidence-Name", filepath.Base(input.Path))
	req.Header.Set("X-Terrace-Evidence-SHA256", hash)
	resp, err := c.endpoint.client.Do(req)
	if err != nil {
		return "", errors.New("bridge evidence upload failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("bridge evidence upload rejected (HTTP %d)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	var receipt uploadReceipt
	if err != nil || len(body) > 4096 || json.Unmarshal(body, &receipt) != nil || !component.MatchString(receipt.ID) || receipt.SHA != hash || receipt.Size != len(data) {
		return "", errors.New("invalid bridge evidence receipt")
	}
	return receipt.ID, nil
}
