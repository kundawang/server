package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/database"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/ratelimit"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ratePublishOutcome captures the HTTP-visible result of one direct handler call.
type ratePublishOutcome struct {
	code       int
	retryAfter string
}

// acceptanceCountingNotifier counts real-time pushes per application.
type acceptanceCountingNotifier struct {
	mu     sync.Mutex
	pushes map[uint]int
	total  int
}

func newAcceptanceCountingNotifier() *acceptanceCountingNotifier {
	return &acceptanceCountingNotifier{pushes: make(map[uint]int)}
}

func (n *acceptanceCountingNotifier) Notify(_ uint, msg *model.MessageExternal) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.total++
	n.pushes[msg.ApplicationID]++
}

func (n *acceptanceCountingNotifier) pushCount(appID uint) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.pushes[appID]
}

func (n *acceptanceCountingNotifier) totalPushes() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.total
}

// acceptanceFlakyDB wraps the test database and injects exactly one failure
// into CreateMessage for the configured application.
type acceptanceFlakyDB struct {
	*testdb.Database
	failAppID uint
	failOnce  atomic.Bool
	failures  atomic.Int32
}

func (d *acceptanceFlakyDB) CreateMessage(msg *model.Message) error {
	if msg.ApplicationID == d.failAppID && d.failOnce.CompareAndSwap(true, false) {
		d.failures.Add(1)
		return errors.New("injected database failure: messages table is unavailable")
	}
	return d.Database.CreateMessage(msg)
}

func publishRateLimited(h *MessageAPI, authFn func(*gin.Context), body string) ratePublishOutcome {
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/message", strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	if authFn != nil {
		authFn(ctx)
	}
	h.CreateMessage(ctx)
	return ratePublishOutcome{code: rec.Code, retryAfter: rec.Header().Get("Retry-After")}
}

func publishAsApp(h *MessageAPI, app *model.Application, body string) ratePublishOutcome {
	return publishRateLimited(h, func(ctx *gin.Context) { auth.RegisterApplication(ctx, app) }, body)
}

func concurrentPublishAsApp(h *MessageAPI, app *model.Application, n int, prefix string) []ratePublishOutcome {
	outcomes := make([]ratePublishOutcome, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"title":%q,"message":%q}`,
				fmt.Sprintf("%s-title-%d", prefix, i), fmt.Sprintf("%s-message-%d", prefix, i))
			outcomes[i] = publishAsApp(h, app, body)
		}(i)
	}
	wg.Wait()
	return outcomes
}

func countStatusCodes(outcomes []ratePublishOutcome) map[int]int {
	codes := make(map[int]int)
	for _, o := range outcomes {
		codes[o.code]++
	}
	return codes
}

var acceptanceClockStart = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// TestRateLimitAcceptance_TwoAppsConcurrentPublishingWithDBFailure is the
// headline acceptance scenario from the task:
//   - a fake clock drives the quota windows,
//   - two applications with independent quotas,
//   - 100 concurrent publishers against each app,
//   - exactly one database failure injected into app A's message insert,
//   - verification of persisted message counts and real-time push counts,
//     and of the 429 + Retry-After outcomes for over-quota requests.
func TestRateLimitAcceptance_TwoAppsConcurrentPublishingWithDBFailure(t *testing.T) {
	mode.Set(mode.TestDev)
	clock := ratelimit.NewFakeClock(acceptanceClockStart)
	db := testdb.NewDB(t)
	defer db.Close()

	const ownerID = uint(42)
	db.NewUser(ownerID)

	// App A is the "runaway" app: 60 messages/minute with a burst of 5.
	appA := &model.Application{
		ID: 1, UserID: ownerID, Token: "app-a-token", Name: "runaway-app-a",
		RateLimitPerMinute: 60, RateLimitBurst: 5,
	}
	require.NoError(t, db.CreateApplication(appA))
	// App B is a healthy neighbor app with a tighter per-second refill but a
	// larger burst; it must be completely isolated from app A's exhaustion.
	appB := &model.Application{
		ID: 2, UserID: ownerID, Token: "app-b-token", Name: "healthy-app-b",
		RateLimitPerMinute: 30, RateLimitBurst: 8,
	}
	require.NoError(t, db.CreateApplication(appB))

	flakyDB := &acceptanceFlakyDB{Database: db, failAppID: appA.ID}
	flakyDB.failOnce.Store(true)
	notifier := newAcceptanceCountingNotifier()
	limiter := ratelimit.New(database.NewRateLimitStore(db.GormDatabase), clock)
	h := &MessageAPI{DB: flakyDB, Notifier: notifier, RateLimiter: limiter}

	const publishers = 100
	var wg sync.WaitGroup
	var outA, outB []ratePublishOutcome
	wg.Add(2)
	go func() { defer wg.Done(); outA = concurrentPublishAsApp(h, appA, publishers, "a") }()
	go func() { defer wg.Done(); outB = concurrentPublishAsApp(h, appB, publishers, "b") }()
	wg.Wait()

	codesA := countStatusCodes(outA)
	codesB := countStatusCodes(outB)

	// App A: exactly the burst of 5 deductions are admitted; one of those
	// message inserts is the injected failure (500), leaving 4 stored and
	// 4 pushes. The other 95 requests are rate limited.
	assert.Equal(t, 4, codesA[http.StatusOK], "app A successful publishes")
	assert.Equal(t, 1, codesA[http.StatusInternalServerError], "app A injected DB failure surfaces as 500")
	assert.Equal(t, 95, codesA[http.StatusTooManyRequests], "app A over-quota rejections")
	assert.Equal(t, int32(1), flakyDB.failures.Load(), "exactly one DB failure was injected")

	// App B: its own burst of 8 is admitted, no failure, 92 rejected.
	assert.Equal(t, 8, codesB[http.StatusOK], "app B successful publishes")
	assert.Equal(t, 0, codesB[http.StatusInternalServerError], "app B unaffected by app A's DB failure")
	assert.Equal(t, 92, codesB[http.StatusTooManyRequests], "app B over-quota rejections")

	// Every rejection carries a retryable delay matching the refill rate:
	// app A refills 1 token/s -> Retry-After 1; app B refills 0.5 token/s
	// -> the empty bucket needs 2 seconds for the next token.
	for _, o := range outA {
		if o.code == http.StatusTooManyRequests {
			assert.Equal(t, "1", o.retryAfter, "app A Retry-After")
		}
	}
	for _, o := range outB {
		if o.code == http.StatusTooManyRequests {
			assert.Equal(t, "2", o.retryAfter, "app B Retry-After")
		}
	}

	// Storage counts must equal the successful handler responses.
	msgsA, err := db.GetMessagesByApplication(appA.ID)
	require.NoError(t, err)
	assert.Len(t, msgsA, 4, "exactly four messages persisted for app A")
	msgsB, err := db.GetMessagesByApplication(appB.ID)
	require.NoError(t, err)
	assert.Len(t, msgsB, 8, "exactly eight messages persisted for app B")
	for _, m := range msgsA {
		assert.Equal(t, appA.ID, m.ApplicationID)
	}
	for _, m := range msgsB {
		assert.Equal(t, appB.ID, m.ApplicationID)
	}

	// Real-time push counts must match storage exactly: Notify runs only after
	// a committed insert, and rejected/failed requests never notify.
	assert.Equal(t, 4, notifier.pushCount(appA.ID), "app A push count == stored count")
	assert.Equal(t, 8, notifier.pushCount(appB.ID), "app B push count == stored count")
	assert.Equal(t, 12, notifier.totalPushes(), "total push count == total stored count")
}

// TestRateLimitAcceptance_FakeClockRefillAndRestart verifies that advancing
// the fake clock restores quota and that a fresh limiter/store instance over
// the same database (a restart) does not clear an unfinished window.
func TestRateLimitAcceptance_FakeClockRefillAndRestart(t *testing.T) {
	mode.Set(mode.TestDev)
	clock := ratelimit.NewFakeClock(acceptanceClockStart)
	db := testdb.NewDB(t)
	defer db.Close()
	db.NewUser(7)

	app := &model.Application{
		ID: 3, UserID: 7, Token: "app-restart", Name: "restart-app",
		RateLimitPerMinute: 60, RateLimitBurst: 3,
	}
	require.NoError(t, db.CreateApplication(app))
	notifier := newAcceptanceCountingNotifier()
	h := &MessageAPI{
		DB:          db,
		Notifier:    notifier,
		RateLimiter: ratelimit.New(database.NewRateLimitStore(db.GormDatabase), clock),
	}

	for i := 0; i < 3; i++ {
		o := publishAsApp(h, app, fmt.Sprintf(`{"message":"burst-%d"}`, i))
		assert.Equal(t, http.StatusOK, o.code)
	}
	o := publishAsApp(h, app, `{"message":"rejected"}`)
	require.Equal(t, http.StatusTooManyRequests, o.code)
	assert.Equal(t, "1", o.retryAfter)

	// Simulate a restart: new limiter and store objects, same database file
	// (in-memory shared DB handle here; the database-level restart test uses a
	// real file) and the same fake clock.
	hRestarted := &MessageAPI{
		DB:          db,
		Notifier:    notifier,
		RateLimiter: ratelimit.New(database.NewRateLimitStore(db.GormDatabase), clock),
	}
	o = publishAsApp(hRestarted, app, `{"message":"after-restart"}`)
	assert.Equal(t, http.StatusTooManyRequests, o.code, "restart must not reset the unfinished window")

	// One second of fake time refills exactly one token.
	clock.Advance(time.Second)
	o = publishAsApp(hRestarted, app, `{"message":"refilled-1s"}`)
	assert.Equal(t, http.StatusOK, o.code)

	// Ten more seconds refill up to the burst cap of 3.
	clock.Advance(10 * time.Second)
	for i := 0; i < 3; i++ {
		o = publishAsApp(hRestarted, app, fmt.Sprintf(`{"message":"after-refill-%d"}`, i))
		assert.Equal(t, http.StatusOK, o.code)
	}
	o = publishAsApp(hRestarted, app, `{"message":"again-exhausted"}`)
	assert.Equal(t, http.StatusTooManyRequests, o.code)

	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	assert.Len(t, msgs, 7, "3 initial + 1 after refill + 3 capped refill")
	assert.Equal(t, 7, notifier.pushCount(app.ID))
}

// TestRateLimitAcceptance_SharedAcrossAuthMethods proves the per-app rule is
// shared by application tokens, client tokens (with body appid) and basic
// auth / user context, including concurrent same-user requests covered by the
// headline test.
func TestRateLimitAcceptance_SharedAcrossAuthMethods(t *testing.T) {
	mode.Set(mode.TestDev)
	clock := ratelimit.NewFakeClock(acceptanceClockStart)
	db := testdb.NewDB(t)
	defer db.Close()
	userBuilder := db.User(5)
	app := &model.Application{
		ID: 7, UserID: 5, Token: "app-token-7", Name: "shared-rule-app",
		RateLimitPerMinute: 60, RateLimitBurst: 3,
	}
	require.NoError(t, db.CreateApplication(app))
	userBuilder.NewClientWithToken(1, "client-token-1")
	notifier := newAcceptanceCountingNotifier()
	h := &MessageAPI{
		DB:          db,
		Notifier:    notifier,
		RateLimiter: ratelimit.New(database.NewRateLimitStore(db.GormDatabase), clock),
	}

	// Application token authenticates the app directly.
	o := publishRateLimited(h, func(ctx *gin.Context) { auth.RegisterApplication(ctx, app) },
		`{"message":"via-app-token"}`)
	assert.Equal(t, http.StatusOK, o.code)

	// Client token resolves the same app via the body appid and ownership.
	o = publishRateLimited(h, func(ctx *gin.Context) {
		auth.RegisterClient(ctx, &model.Client{ID: 1, Token: "client-token-1", UserID: 5})
	}, `{"appid":7,"message":"via-client-token"}`)
	assert.Equal(t, http.StatusOK, o.code)

	// Basic-auth style user context resolves the same app via body appid.
	o = publishRateLimited(h, func(ctx *gin.Context) { test.WithUser(ctx, 5) },
		`{"appid":7,"message":"via-basic-auth-user"}`)
	assert.Equal(t, http.StatusOK, o.code)

	// The shared bucket is now exhausted regardless of credential type.
	o = publishRateLimited(h, func(ctx *gin.Context) { auth.RegisterApplication(ctx, app) },
		`{"message":"fourth-any-auth"}`)
	assert.Equal(t, http.StatusTooManyRequests, o.code)
	assert.Equal(t, "1", o.retryAfter)

	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	assert.Len(t, msgs, 3)
	assert.Equal(t, 3, notifier.pushCount(app.ID))
}

// TestRateLimitAcceptance_UnconfiguredAppRemainsUnlimited verifies that apps
// without rate configuration keep the legacy behavior under concurrency and
// create no rate-limit state.
func TestRateLimitAcceptance_UnconfiguredAppRemainsUnlimited(t *testing.T) {
	mode.Set(mode.TestDev)
	clock := ratelimit.NewFakeClock(acceptanceClockStart)
	db := testdb.NewDB(t)
	defer db.Close()
	db.NewUser(9)
	app := &model.Application{ID: 9, UserID: 9, Token: "plain-app", Name: "no-rate-config"}
	require.NoError(t, db.CreateApplication(app))
	notifier := newAcceptanceCountingNotifier()
	h := &MessageAPI{
		DB:          db,
		Notifier:    notifier,
		RateLimiter: ratelimit.New(database.NewRateLimitStore(db.GormDatabase), clock),
	}

	outcomes := concurrentPublishAsApp(h, app, 50, "plain")
	codes := countStatusCodes(outcomes)
	assert.Equal(t, 50, codes[http.StatusOK])
	assert.Equal(t, 0, codes[http.StatusTooManyRequests])

	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	assert.Len(t, msgs, 50)
	assert.Equal(t, 50, notifier.totalPushes())

	var states []model.RateLimitState
	require.NoError(t, db.DB.Where("app_id = ?", app.ID).Find(&states).Error)
	assert.Empty(t, states, "unconfigured apps must not persist rate-limit state")
}

// TestRateLimitAcceptance_UpdateAndDeleteIsolateState verifies that changing
// the rate configuration starts from a fresh bucket and that deleting an app
// removes its state so a new application reusing the id is not polluted.
func TestRateLimitAcceptance_UpdateAndDeleteIsolateState(t *testing.T) {
	mode.Set(mode.TestDev)
	clock := ratelimit.NewFakeClock(acceptanceClockStart)
	db := testdb.NewDB(t)
	defer db.Close()
	db.NewUser(42)

	limiter := ratelimit.New(database.NewRateLimitStore(db.GormDatabase), clock)
	notifier := newAcceptanceCountingNotifier()
	msgAPI := &MessageAPI{DB: db, Notifier: notifier, RateLimiter: limiter}
	appAPI := &ApplicationAPI{DB: db, RateLimiter: limiter}

	app := &model.Application{
		ID: 1, UserID: 42, Token: "token-v1", Name: "mutable-app",
		RateLimitPerMinute: 60, RateLimitBurst: 3,
	}
	require.NoError(t, db.CreateApplication(app))

	// Exhaust the original burst of 3.
	for i := 0; i < 3; i++ {
		o := publishAsApp(msgAPI, app, fmt.Sprintf(`{"message":"old-%d"}`, i))
		assert.Equal(t, http.StatusOK, o.code)
	}
	o := publishAsApp(msgAPI, app, `{"message":"old-exhausted"}`)
	require.Equal(t, http.StatusTooManyRequests, o.code)

	// Owner updates the app through the management API, raising burst to 10.
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPut, "/application/1",
		strings.NewReader(`{"name":"mutable-app","rateLimitPerMinute":60,"rateLimitBurst":10}`))
	ctx.Request.Header.Set("Content-Type", "application/json")
	ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	test.WithUser(ctx, 42)
	appAPI.UpdateApplication(ctx)
	require.Equal(t, http.StatusOK, rec.Code, "update response: %s", rec.Body.String())

	// The publisher must use the freshly loaded configuration (as the auth
	// middleware does in production) and get the new full burst.
	updated, err := db.GetApplicationByID(1)
	require.NoError(t, err)
	require.Equal(t, 10, updated.RateLimitBurst)
	for i := 0; i < 10; i++ {
		o := publishAsApp(msgAPI, updated, fmt.Sprintf(`{"message":"new-burst-%d"}`, i))
		assert.Equal(t, http.StatusOK, o.code, "updated burst message %d", i)
	}
	o = publishAsApp(msgAPI, updated, `{"message":"new-burst-exhausted"}`)
	assert.Equal(t, http.StatusTooManyRequests, o.code)

	// Delete the application through the management API.
	delRec := httptest.NewRecorder()
	delCtx, _ := gin.CreateTestContext(delRec)
	delCtx.Request = httptest.NewRequest(http.MethodDelete, "/application/1", nil)
	delCtx.Params = gin.Params{{Key: "id", Value: "1"}}
	test.WithUser(delCtx, 42)
	appAPI.DeleteApplication(delCtx)
	require.Equal(t, http.StatusOK, delRec.Code)
	db.AssertAppNotExist(1)
	var states []model.RateLimitState
	require.NoError(t, db.DB.Where("app_id = ?", 1).Find(&states).Error)
	assert.Empty(t, states, "deletion removes the rate-limit state row")

	// A brand-new application reusing id 1 with the same limits must start
	// with a clean bucket, not inherit the deleted app's exhausted state.
	reborn := &model.Application{
		ID: 1, UserID: 42, Token: "token-v2", Name: "reborn-app",
		RateLimitPerMinute: 60, RateLimitBurst: 3,
	}
	require.NoError(t, db.CreateApplication(reborn))
	for i := 0; i < 3; i++ {
		o := publishAsApp(msgAPI, reborn, fmt.Sprintf(`{"message":"reborn-%d"}`, i))
		assert.Equal(t, http.StatusOK, o.code, "reborn app burst message %d", i)
	}
	o = publishAsApp(msgAPI, reborn, `{"message":"reborn-exhausted"}`)
	assert.Equal(t, http.StatusTooManyRequests, o.code, "new app gets its own fresh quota")

	// Deleting the application also removed its messages (existing Gotify
	// behavior); the reborn app therefore owns exactly its 3 new messages.
	// The counting notifier, in contrast, observed every accepted publish
	// across all phases: 3 (original) + 10 (updated) + 3 (reborn) = 16 pushes.
	rebornMsgs, err := db.GetMessagesByApplication(1)
	require.NoError(t, err)
	assert.Len(t, rebornMsgs, 3)
	assert.Equal(t, 16, notifier.pushCount(1))
	assert.Equal(t, 16, notifier.totalPushes())
}
