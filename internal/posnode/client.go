package posnode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Client struct {
	URL  string
	HTTP *http.Client
}

func NewClient(url string) *Client {
	return &Client{URL: strings.TrimRight(url, "/"), HTTP: &http.Client{Timeout: 15 * time.Second}}
}

func (c *Client) Request(ctx context.Context, method, path string, body, result any) (int, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, reader)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, (8<<20)+1))
	if err != nil {
		return response.StatusCode, err
	}
	if len(data) > 8<<20 {
		return response.StatusCode, errors.New("RPC response exceeds limit")
	}
	if response.StatusCode >= 400 && response.StatusCode != 422 {
		var message struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &message) == nil && message.Error != "" {
			return response.StatusCode, errors.New(message.Error)
		}
		return response.StatusCode, fmt.Errorf("RPC HTTP %d", response.StatusCode)
	}
	if result != nil {
		if err := json.Unmarshal(data, result); err != nil {
			return response.StatusCode, err
		}
	}
	return response.StatusCode, nil
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	var status Status
	_, err := c.Request(ctx, "GET", "/status", nil, &status)
	return status, err
}
func (c *Client) Account(ctx context.Context, address string) (AccountResponse, error) {
	var account AccountResponse
	_, err := c.Request(ctx, "GET", "/accounts/"+address, nil, &account)
	return account, err
}
func (c *Client) Transaction(ctx context.Context, hash string) (TransactionResponse, error) {
	var result TransactionResponse
	_, err := c.Request(ctx, "GET", "/transactions/"+hash, nil, &result)
	return result, err
}
func (c *Client) Submit(ctx context.Context, data []byte) (TransactionResponse, error) {
	var result TransactionResponse
	_, err := c.Request(ctx, "POST", "/transactions", struct {
		Bytes []byte `json:"bytes"`
	}{data}, &result)
	return result, err
}

func (c *Client) WaitTransaction(ctx context.Context, hash string) (TransactionResponse, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		var result TransactionResponse
		code, err := c.Request(ctx, "GET", "/transactions/"+hash, nil, &result)
		if err == nil && result.Height > 0 {
			if result.Hash != hash {
				return result, errors.New("RPC returned a different transaction hash")
			}
			return result, nil
		}
		if err != nil && code != 404 {
			return result, err
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-ticker.C:
		}
	}
}
