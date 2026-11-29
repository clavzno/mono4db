package ddbms

import (
	"context"
	"net/http"
	"strings"
	"transaction_management/internal/httpx"
)

// IsPeerHealthy probes a peer node's GET /internal/health endpoint and
// returns true only if the request succeeds with HTTP 200 OK.
func IsPeerHealthy(ctx context.Context, client *http.Client, baseURL string) bool {
	url := strings.TrimRight(baseURL, "/") + "/internal/health"
	status, err := httpx.GetJSON(ctx, client, url, nil)
	return err == nil && status == http.StatusOK
}
