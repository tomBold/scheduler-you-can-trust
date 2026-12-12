package api

import (
	"net/http"
	"strconv"

	"scheduler-you-can-trust/internal/store"
)

const (
	defaultRunsPageSize = 50
	maxRunsPageSize     = 200
)

type runsPage struct {
	Runs       []store.Run `json:"runs"`
	NextCursor *string     `json:"next_cursor"`
}

func (h *handler) listRuns(w http.ResponseWriter, r *http.Request) {
	scheduleID := r.PathValue("id")
	limit, ok := positiveIntParam(r, "limit", defaultRunsPageSize)
	if !ok || limit > maxRunsPageSize {
		writeError(w, http.StatusBadRequest, "limit must be a whole number from 1 to "+strconv.Itoa(maxRunsPageSize))
		return
	}
	olderThanRunID, ok := positiveIntParam(r, "cursor", 0)
	if !ok {
		writeError(w, http.StatusBadRequest, "cursor must be a next_cursor value from a previous page")
		return
	}

	existed, err := h.store.ScheduleEverExisted(r.Context(), scheduleID)
	if err == nil && !existed {
		err = store.ErrNotFound
	}
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}

	runs, err := h.store.ListRunsNewestFirst(r.Context(), scheduleID, int64(olderThanRunID), limit+1)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}

	page := runsPage{Runs: runs}
	if len(runs) > limit {
		page.Runs = runs[:limit]
		cursor := strconv.FormatInt(page.Runs[limit-1].ID, 10)
		page.NextCursor = &cursor
	}
	writeJSON(w, http.StatusOK, page)
}

func positiveIntParam(r *http.Request, name string, fallback int) (value int, ok bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.Atoi(raw)
	return value, err == nil && value >= 1
}
