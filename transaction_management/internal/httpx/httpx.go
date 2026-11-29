// Package httpx holds the HTTP helpers shared by the node's handlers.
package httpx

import (
	"encoding/json"
	"net/http"
)

// WriteJSON responds with status and v encoded as JSON.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
