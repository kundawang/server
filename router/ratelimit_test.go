package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mustJSONBody(t *testing.T, value any) *bytes.Reader {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return bytes.NewReader(raw)
}

// TestRateLimitHTTPEndToEnd exercises the wired router with a real HTTP
// server: an owner configures a per-app quota + burst via the management API,
// concurrent publishers hit POST /message with the app token, and the test
// verifies 200/429 counts, the Retry-After header, the error body and the
// persisted message count. A second unconfigured app must stay unlimited and
// independent.
func TestRateLimitHTTPEndToEnd(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	g, closable := Create(
		db.GormDatabase,
		&model.VersionInfo{Version: "test", Commit: "test", BuildDate: "now"},
		&config.Configuration{PassStrength: 5, LocalAuthEnabled: true},
	)
	defer closable()
	server := httptest.NewServer(g)
	defer server.Close()

	httpClient := &http.Client{}

	// Owner (default admin/admin password "pw") creates a rate-limited app.
	createReq, err := http.NewRequest(http.MethodPost, server.URL+"/application",
		mustJSONBody(t, map[string]any{
			"name":               "http-rate-app",
			"rateLimitPerMinute": 60,
			"rateLimitBurst":     5,
		}))
	require.NoError(t, err)
	createReq.SetBasicAuth("admin", "pw")
	createReq.Header.Set("Content-Type", "application/json")
	res, err := httpClient.Do(createReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode)
	var createdApp model.Application
	require.NoError(t, json.NewDecoder(res.Body).Decode(&createdApp))
	res.Body.Close()
	require.NotEmpty(t, createdApp.Token)
	assert.Equal(t, 60, createdApp.RateLimitPerMinute)
	assert.Equal(t, 5, createdApp.RateLimitBurst)

	// A second app without rate configuration must remain unlimited.
	createPlainReq, err := http.NewRequest(http.MethodPost, server.URL+"/application",
		mustJSONBody(t, map[string]any{"name": "http-plain-app"}))
	require.NoError(t, err)
	createPlainReq.SetBasicAuth("admin", "pw")
	createPlainReq.Header.Set("Content-Type", "application/json")
	resPlain, err := httpClient.Do(createPlainReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resPlain.StatusCode)
	var plainApp model.Application
	require.NoError(t, json.NewDecoder(resPlain.Body).Decode(&plainApp))
	resPlain.Body.Close()
	require.NotEmpty(t, plainApp.Token)
	assert.Equal(t, 0, plainApp.RateLimitPerMinute)

	// Precompute per-request bodies so no test assertion helper runs in a
	// worker goroutine.
	const limitedPublishers = 20
	limitedBodies := make([]string, limitedPublishers)
	for i := range limitedBodies {
		raw, marshalErr := json.Marshal(map[string]any{"message": fmt.Sprintf("limited-%d", i), "title": "t"})
		require.NoError(t, marshalErr)
		limitedBodies[i] = string(raw)
	}

	// 20 concurrent publishes to the limited app: burst 5 succeeds, 15 are
	// rejected with 429 + Retry-After.
	var okCount, limitedCount int64
	var wg sync.WaitGroup
	for i := 0; i < limitedPublishers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req, reqErr := http.NewRequest(http.MethodPost, server.URL+"/message", strings.NewReader(limitedBodies[i]))
			if reqErr != nil {
				t.Errorf("build request: %v", reqErr)
				return
			}
			req.Header.Set("X-Gotify-Key", createdApp.Token)
			req.Header.Set("Content-Type", "application/json")
			resp, doErr := httpClient.Do(req)
			if doErr != nil {
				t.Errorf("publish: %v", doErr)
				return
			}
			defer resp.Body.Close()
			switch resp.StatusCode {
			case http.StatusOK:
				atomic.AddInt64(&okCount, 1)
			case http.StatusTooManyRequests:
				atomic.AddInt64(&limitedCount, 1)
				// All rejections happen at the same fixed test clock with an
				// empty bucket (refill 1 token/s), so Retry-After is 1 second.
				assert.Equal(t, "1", resp.Header.Get("Retry-After"))
				var apiErr model.Error
				if decodeErr := json.NewDecoder(resp.Body).Decode(&apiErr); decodeErr != nil {
					t.Errorf("decode 429 body: %v", decodeErr)
					return
				}
				assert.Equal(t, http.StatusTooManyRequests, apiErr.ErrorCode)
				assert.Contains(t, apiErr.ErrorDescription, "rate limit exceeded")
			default:
				t.Errorf("unexpected status %d", resp.StatusCode)
			}
		}(i)
	}
	wg.Wait()

	assert.Equal(t, int64(5), okCount, "exactly the burst size is accepted over HTTP")
	assert.Equal(t, int64(15), limitedCount, "all excess requests get 429")

	// The owner sees exactly the 5 stored messages for the limited app.
	listReq, err := http.NewRequest(http.MethodGet, server.URL+"/message?limit=200", nil)
	require.NoError(t, err)
	listReq.SetBasicAuth("admin", "pw")
	listRes, err := httpClient.Do(listReq)
	require.NoError(t, err)
	defer listRes.Body.Close()
	require.Equal(t, http.StatusOK, listRes.StatusCode)
	var paged model.PagedMessages
	require.NoError(t, json.NewDecoder(listRes.Body).Decode(&paged))
	assert.Len(t, paged.Messages, 5)
	for _, msg := range paged.Messages {
		assert.Equal(t, createdApp.ID, msg.ApplicationID)
	}

	// 10 concurrent publishes to the unconfigured app all succeed, proving the
	// legacy behavior and per-app isolation over the real stack.
	const plainPublishers = 10
	plainBodies := make([]string, plainPublishers)
	for i := range plainBodies {
		raw, marshalErr := json.Marshal(map[string]any{"message": fmt.Sprintf("plain-%d", i)})
		require.NoError(t, marshalErr)
		plainBodies[i] = string(raw)
	}
	var plainOK int64
	var plainWg sync.WaitGroup
	for i := 0; i < plainPublishers; i++ {
		plainWg.Add(1)
		go func(i int) {
			defer plainWg.Done()
			req, reqErr := http.NewRequest(http.MethodPost, server.URL+"/message", strings.NewReader(plainBodies[i]))
			if reqErr != nil {
				t.Errorf("build plain request: %v", reqErr)
				return
			}
			req.Header.Set("X-Gotify-Key", plainApp.Token)
			req.Header.Set("Content-Type", "application/json")
			resp, doErr := httpClient.Do(req)
			if doErr != nil {
				t.Errorf("plain publish: %v", doErr)
				return
			}
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				atomic.AddInt64(&plainOK, 1)
			} else {
				t.Errorf("unconfigured app publish %d got status %d", i, resp.StatusCode)
			}
		}(i)
	}
	plainWg.Wait()
	assert.Equal(t, int64(plainPublishers), plainOK)
}
