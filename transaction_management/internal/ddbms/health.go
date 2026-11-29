package ddbms

import (
	"context"
	"net/http"
	"strings"
	"transaction_management/internal/httpx"
)

// IsPeerHealthy checks if a peer Node is healthy.
func IsPeerHealthy(ctx context.Context, client *http.Client, baseURL string) bool {
	url := strings.TrimRight(baseURL, "/") + "/internal/health"
	status, err := httpx.GetJSON(ctx, client, url, nil)
	return err == nil && status == http.StatusOK
}
