package api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"

	"scheduler-you-can-trust/internal/scheduler"
	"scheduler-you-can-trust/internal/store"
)

func newScheduleID() string {
	random := make([]byte, 16)
	_, _ = rand.Read(random)
	return hex.EncodeToString(random)
}

func withDefaultTimezone(def store.Definition) store.Definition {
	if def.Timezone == "" {
		def.Timezone = scheduler.DefaultTimezone
	}
	return def
}

func (h *handler) createSchedule(w http.ResponseWriter, r *http.Request) {
	var def store.Definition
	if !decodeStrictJSON(w, r, &def) {
		return
	}
	if def.ID != "" {
		writeError(w, http.StatusBadRequest, "id is chosen by the service on create; use POST /schedules/import to create a schedule with an id of your own")
		return
	}
	def = withDefaultTimezone(def)
	def.ID = newScheduleID()
	if err := scheduler.Validate(def); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	now := scheduler.Now()
	nextDueAt, err := scheduler.NextDue(def, now)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	schedule := store.Schedule{Definition: def, NextDueAt: nextDueAt, CreatedAt: now}
	if err := h.store.CreateSchedule(r.Context(), schedule); err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, schedule)
}

func (h *handler) listSchedules(w http.ResponseWriter, r *http.Request) {
	schedules, err := h.store.ListSchedules(r.Context())
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, schedules)
}

func (h *handler) getSchedule(w http.ResponseWriter, r *http.Request) {
	h.writeSchedule(w, r, r.PathValue("id"))
}

func (h *handler) writeSchedule(w http.ResponseWriter, r *http.Request, id string) {
	schedule, err := h.store.GetSchedule(r.Context(), id)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, schedule)
}

func (h *handler) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	if err := h.store.DeleteSchedule(r.Context(), r.PathValue("id"), scheduler.Now()); err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) pauseSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.store.PauseSchedule(r.Context(), id); err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	h.writeSchedule(w, r, id)
}

func (h *handler) resumeSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	schedule, err := h.store.GetSchedule(r.Context(), id)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	if !schedule.Paused {
		writeJSON(w, http.StatusOK, schedule)
		return
	}

	nextDueAt, err := scheduler.NextDue(schedule.Definition, scheduler.Now())
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	// No row changed means another request resumed or deleted the schedule after it was read above:
	// writeSchedule reads it again, so an active schedule is returned as is and a deleted one gives 404.
	if err := h.store.ResumeSchedule(r.Context(), id, nextDueAt); err != nil && !errors.Is(err, store.ErrNotFound) {
		h.writeStoreError(w, r, err)
		return
	}
	h.writeSchedule(w, r, id)
}
