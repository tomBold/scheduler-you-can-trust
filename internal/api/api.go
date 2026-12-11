// Package api holds the HTTP handlers of the scheduling service.
//
// Only /healthz exists so far. The schedule, run-history and export/import
// endpoints from the brief are not implemented yet.
package api

import (
	"encoding/json"
	"net/http"
)

// NewHandler returns the HTTP handler for the whole service.
func NewHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	return mux
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}
