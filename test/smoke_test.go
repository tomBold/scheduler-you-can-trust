package test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServiceStartsAndRestartsOnTheSameDatabaseAfterKill(t *testing.T) {
	databasePath := newDatabasePath(t)
	first := startService(t, databasePath)
	assertHealthy(t, first)

	first.kill()
	_, _, err := first.healthz()
	require.Error(t, err, "the killed service must no longer answer")

	second := startService(t, databasePath)
	assertHealthy(t, second)
}

func assertHealthy(t *testing.T, svc *service) {
	t.Helper()
	status, body, err := svc.healthz()
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"status":"ok"}`, body)
}
