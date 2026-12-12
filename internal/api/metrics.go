package api

import (
	"fmt"
	"net/http"
	"strings"

	"scheduler-you-can-trust/internal/store"
)

const prometheusTextFormat = "text/plain; version=0.0.4; charset=utf-8"

func (h *handler) writeMetrics(w http.ResponseWriter, r *http.Request) {
	occurrences, err := h.store.OccurrencesPerStatus(r.Context())
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	active, paused, err := h.store.CountSchedules(r.Context())
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}

	var body strings.Builder
	body.WriteString("# HELP scheduler_occurrences Due occurrences in the run history, by the status of their run.\n")
	body.WriteString("# TYPE scheduler_occurrences gauge\n")
	for _, status := range store.Statuses {
		fmt.Fprintf(&body, "scheduler_occurrences{status=%q} %d\n", status, occurrences[status])
	}
	body.WriteString("# HELP scheduler_schedules Schedules that are not deleted, by state.\n")
	body.WriteString("# TYPE scheduler_schedules gauge\n")
	fmt.Fprintf(&body, "scheduler_schedules{state=\"active\"} %d\n", active)
	fmt.Fprintf(&body, "scheduler_schedules{state=\"paused\"} %d\n", paused)

	w.Header().Set("Content-Type", prometheusTextFormat)
	_, _ = w.Write([]byte(body.String()))
}
