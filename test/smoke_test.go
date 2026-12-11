package test

import (
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServiceStartsAndRestartsAfterKill(t *testing.T) {
	first := startService(t)
	assertHealthy(t, first)

	first.kill()
	_, err := http.Get(first.baseURL + "/healthz")
	require.Error(t, err, "the killed service must no longer answer")

	second := startService(t)
	assertHealthy(t, second)
}

func assertHealthy(t *testing.T, svc *service) {
	t.Helper()
	resp, err := http.Get(svc.baseURL + "/healthz")
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.JSONEq(t, `{"status":"ok"}`, string(body))
}
