package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"scheduler-you-can-trust/internal/store"
)

const maxRequestBodyBytes = 1 << 20

type handler struct {
	store  *store.Store
	logger *slog.Logger
}

func NewHandler(st *store.Store, logger *slog.Logger) http.Handler {
	h := &handler{store: st, logger: logger}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	mux.HandleFunc("GET /metrics", h.writeMetrics)
	mux.HandleFunc("POST /schedules", h.createSchedule)
	mux.HandleFunc("GET /schedules", h.listSchedules)
	mux.HandleFunc("GET /schedules/{id}", h.getSchedule)
	mux.HandleFunc("DELETE /schedules/{id}", h.deleteSchedule)
	mux.HandleFunc("POST /schedules/{id}/pause", h.pauseSchedule)
	mux.HandleFunc("POST /schedules/{id}/resume", h.resumeSchedule)
	mux.HandleFunc("GET /schedules/{id}/runs", h.listRuns)
	mux.HandleFunc("GET /schedules/export", h.exportSchedules)
	mux.HandleFunc("POST /schedules/import", h.importSchedules)
	return mux
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func (h *handler) writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	h.logger.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}
