package fragmentation

import (
	"context"
	"net/http"
	"strings"

	"transaction_management/internal/ddbms"
	"transaction_management/internal/httpx"
)

// bootstrapRowsRequest is the JSON body of POST /internal/bootstrap/rows.
type bootstrapRowsRequest struct {
	Rows []ddbms.Row `json:"rows"`
}

// sendMeta sends bootstrap metadata to a peer node via
// POST /internal/bootstrap/meta.
func sendMeta(ctx context.Context, client *http.Client, baseURL string, m Metadata) error {
	url := strings.TrimRight(baseURL, "/") + "/internal/bootstrap/meta"
	return httpx.PostJSON(ctx, client, url, m)
}

// sendRows sends a batch of rows to a leaf node via
// POST /internal/bootstrap/rows.
func sendRows(ctx context.Context, client *http.Client, baseURL string, rows []ddbms.Row) error {
	url := strings.TrimRight(baseURL, "/") + "/internal/bootstrap/rows"
	return httpx.PostJSON(ctx, client, url, bootstrapRowsRequest{Rows: rows})
}
