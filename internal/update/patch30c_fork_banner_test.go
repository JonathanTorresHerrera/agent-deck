package update

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Patch 30c: on a fork build the passive update check (startup notice,
// `--version` annotation, TUI banner and nudge) reports nothing, even when
// the on-disk cache already holds a newer upstream release. A forced check
// (`agent-deck update --check`) still looks, and AGENTDECK_FORK_UPDATE_CHECK=1
// restores the passive banner.

func seedUpstreamCache(t *testing.T) {
	t.Helper()
	isolateUpdatePaths(t)
	require.NoError(t, saveCache(&UpdateCache{
		CheckedAt:      time.Now(),
		LatestVersion:  "1.16.46",
		CurrentVersion: "1.16.22",
		ReleasesBehind: 24,
	}))
}

func TestPatch30c_ForkSuppressesPassiveCheck(t *testing.T) {
	withUpdateChecksEnabled(t)
	armForkGuard(t)
	t.Setenv(ForkUpdateCheckEnv, "")
	seedUpstreamCache(t)

	info, err := CheckForUpdate("1.16.22", false)
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.False(t, info.Available, "fork build must not advertise an upstream release from the cache")
	assert.Empty(t, info.LatestVersion)
	assert.False(t, ShouldNudge(info))

	cached, err := CachedUpdateInfo("1.16.22")
	require.NoError(t, err)
	assert.Nil(t, cached, "--version must not annotate an upstream release on a fork build")
}

func TestPatch30c_ForkOptInRestoresPassiveCheck(t *testing.T) {
	withUpdateChecksEnabled(t)
	armForkGuard(t)
	t.Setenv(ForkUpdateCheckEnv, "1")
	seedUpstreamCache(t)

	info, err := CheckForUpdate("1.16.22", false)
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.True(t, info.Available)
	assert.Equal(t, "1.16.46", info.LatestVersion)

	cached, err := CachedUpdateInfo("1.16.22")
	require.NoError(t, err)
	require.NotNil(t, cached)
	assert.True(t, cached.Available)
}

func TestPatch30c_ForkOptInOffValuesStaySuppressed(t *testing.T) {
	withUpdateChecksEnabled(t)
	armForkGuard(t)
	seedUpstreamCache(t)
	for _, v := range []string{"0", "false", "no", "off", " "} {
		t.Setenv(ForkUpdateCheckEnv, v)
		info, err := CheckForUpdate("1.16.22", false)
		require.NoError(t, err)
		assert.False(t, info.Available, "value %q must not opt back in", v)
	}
}

func TestPatch30c_ForcedCheckStillLooksUpstream(t *testing.T) {
	withUpdateChecksEnabled(t)
	armForkGuard(t)
	t.Setenv(ForkUpdateCheckEnv, "")
	isolateUpdatePaths(t)

	latest := Release{TagName: "v1.16.46", HTMLURL: "https://example/releases/v1.16.46"}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(latest)
	})
	mux.HandleFunc("/repos/"+GitHubRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]Release{latest})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	origURL := apiBaseURL
	apiBaseURL = srv.URL
	t.Cleanup(func() { apiBaseURL = origURL })

	info, err := CheckForUpdate("1.16.22", true)
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.True(t, info.Available, "`agent-deck update --check` must still report upstream on a fork")
	assert.Equal(t, "1.16.46", info.LatestVersion)
}

func TestPatch30c_StockBuildUnaffected(t *testing.T) {
	withUpdateChecksEnabled(t)
	// ForkInstallBlocked is false in this package's tests (patch30b init).
	require.False(t, ForkInstallBlocked)
	t.Setenv(ForkUpdateCheckEnv, "")
	seedUpstreamCache(t)

	info, err := CheckForUpdate("1.16.22", false)
	require.NoError(t, err)
	assert.True(t, info.Available)
}
