// Package client обращается к API сервера от имени устройства.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/goosecrew/zontik/internal/protocol"
)

// StatusError: сервер ответил отказом.
type StatusError struct {
	Code int
	Text string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("сервер ответил %d: %s", e.Code, e.Text)
}

type Client struct {
	Server string
	Token  string
}

func (c Client) Enroll(ctx context.Context, req protocol.EnrollRequest) (resp protocol.EnrollResponse, err error) {
	return resp, c.post(ctx, "/api/agent/enroll", req, &resp)
}

func (c Client) Sync(ctx context.Context, req protocol.SyncRequest) (resp protocol.SyncResponse, err error) {
	return resp, c.post(ctx, "/api/agent/sync", req, &resp)
}

// Download возвращает файл релиза. Проверять его обязан вызывающий.
func (c Client) Download(ctx context.Context, version string) (io.ReadCloser, error) {
	resp, err := c.do(ctx, http.MethodGet, "/api/agent/releases/"+version, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (c Client) post(ctx context.Context, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodPost, path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (c Client) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Server, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return nil, &StatusError{resp.StatusCode, strings.TrimSpace(string(msg))}
	}
	return resp, nil
}
