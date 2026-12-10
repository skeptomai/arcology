package datastore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// HTTPBackupStore keeps tenant backups on a remote backup-store server (cmd/backupstore, on lab-host in the lab), so they survive the loss of the
// management cluster. The body is the Backup as JSON; the id is the last path element.
type HTTPBackupStore struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

var _ BackupStore = (*HTTPBackupStore)(nil)

func (s *HTTPBackupStore) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (s *HTTPBackupStore) do(ctx context.Context, method, id string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.BaseURL+"/backups/"+url.PathEscape(id), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	return s.client().Do(req)
}

// Put uploads the backup under id.
func (s *HTTPBackupStore) Put(ctx context.Context, id string, b Backup) error {
	buf, err := json.Marshal(b)
	if err != nil {
		return err
	}
	resp, err := s.do(ctx, http.MethodPut, id, bytes.NewReader(buf))
	if err != nil {
		return fmt.Errorf("upload backup %q: %w", id, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("upload backup %q: %s: %s", id, resp.Status, bytes.TrimSpace(msg))
	}
	return nil
}

// Get downloads the backup stored under id.
func (s *HTTPBackupStore) Get(ctx context.Context, id string) (Backup, error) {
	resp, err := s.do(ctx, http.MethodGet, id, nil)
	if err != nil {
		return Backup{}, fmt.Errorf("download backup %q: %w", id, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return Backup{}, fmt.Errorf("backup %q not found", id)
	}
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return Backup{}, fmt.Errorf("download backup %q: %s: %s", id, resp.Status, bytes.TrimSpace(msg))
	}
	var b Backup
	if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
		return Backup{}, fmt.Errorf("decode backup %q: %w", id, err)
	}
	return b, nil
}
