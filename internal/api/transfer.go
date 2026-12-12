package api

import (
	"fmt"
	"net/http"
	"regexp"
	"time"

	"scheduler-you-can-trust/internal/scheduler"
	"scheduler-you-can-trust/internal/store"
)

var importableID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const idTakenByTheExportPath = "export"

func (h *handler) exportSchedules(w http.ResponseWriter, r *http.Request) {
	definitions, err := h.store.ExportDefinitions(r.Context())
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, definitions)
}

func (h *handler) importSchedules(w http.ResponseWriter, r *http.Request) {
	var definitions []store.Definition
	if !decodeStrictJSON(w, r, &definitions) {
		return
	}

	now := scheduler.Now()
	asIfCreatedNow := make([]store.Schedule, len(definitions))
	seen := map[string]bool{}
	for i, def := range definitions {
		def = withDefaultTimezone(def)
		nextDueAt, err := validForImport(def, seen, now)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("schedule %d (id %q): %s; nothing was imported", i, def.ID, err))
			return
		}
		seen[def.ID] = true
		asIfCreatedNow[i] = store.Schedule{Definition: def, NextDueAt: nextDueAt, CreatedAt: now}
	}

	result, err := h.store.ImportSchedules(r.Context(), asIfCreatedNow)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func validForImport(def store.Definition, seen map[string]bool, now time.Time) (nextDueAt time.Time, err error) {
	if !importableID.MatchString(def.ID) {
		return time.Time{}, fmt.Errorf("id must match %s", importableID)
	}
	if def.ID == idTakenByTheExportPath {
		return time.Time{}, fmt.Errorf("id %q cannot be used: GET /schedules/%s is the export endpoint", def.ID, def.ID)
	}
	if seen[def.ID] {
		return time.Time{}, fmt.Errorf("id appears more than once in the import")
	}
	if err := scheduler.Validate(def); err != nil {
		return time.Time{}, err
	}
	return scheduler.NextDue(def, now)
}
