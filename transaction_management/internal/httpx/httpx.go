// Package httpx holds the HTTP helpers shared by the node's handlers and
// inter-node clients.
//
//   - WriteJSON writes a response.
//   - PostJSON sends a request and treats anything but 200 as an error.
//   - GetJSON sends a request and returns the status, so callers can tell "not
//     found" from "unreachable".
//
// Every caller passes its own http.Client, which carries the timeout. A call to
// another node must never be made without one: a peer that doesn't answer in time
// counts as failed.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// WriteJSON responds with status and v encoded as JSON.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// PostJSON sends a JSON-encoded POST request to url and expects HTTP 200.
func PostJSON(ctx context.Context, client *http.Client, url string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal request for %s: %w", url, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request for %s: %w", url, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("post %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("post %s: status %d: %s", url, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// GetJSON sends a GET request to url and returns the HTTP status code.
// If the response is 200 OK and dst is non-nil, the JSON response body
// is decoded into dst (which must be a pointer). A non-nil error is
// returned on request, transport, or JSON decoding failures; non-200
// status codes are returned to the caller with a nil error.
func GetJSON(ctx context.Context, client *http.Client, url string, dst any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, fmt.Errorf("create request for %s: %w", url, err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("get %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK && dst != nil {
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			return resp.StatusCode, fmt.Errorf("decode %s: %w", url, err)
		}
	}

	return resp.StatusCode, nil
}
