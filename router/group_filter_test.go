package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"

	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGroupScenario_TwoUsers_Overlap_Move_Delete_Paging is the acceptance
// verification for user owned application groups. It drives the real router
// over HTTP with two users and checks the exact visible message ids at every
// step: overlapping groups, cross-user group id isolation, moving an app
// between groups, deleting a group, and cursor pagination boundaries.
func TestGroupScenario_TwoUsers_Overlap_Move_Delete_Paging(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDBWithDefaultUser(t) // default admin: id 1, basic auth admin/pw
	t.Cleanup(db.Close)

	// Second user with a client token.
	db.User(2).ClientWithToken(2, "Cuser2")

	g, closable := Create(
		db.GormDatabase,
		&model.VersionInfo{Version: "test", Commit: "test"},
		&config.Configuration{
			Server:           config.Server{MaxBodyBytes: 1 << 20},
			PassStrength:     5,
			LocalAuthEnabled: true,
		},
	)
	t.Cleanup(closable)
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)

	e := &e2eClient{t: t, base: server.URL, http: &http.Client{}}
	adminAuth := func(r *http.Request) { r.SetBasicAuth("admin", "pw") }
	user2Auth := withKey("Cuser2")

	// ---- create applications -------------------------------------------------
	a1 := e.createApp(adminAuth, "a1-ops-shared")
	a2 := e.createApp(adminAuth, "a2-ops")
	a3 := e.createApp(adminAuth, "a3-data")
	a4 := e.createApp(adminAuth, "a4-ungrouped")
	b1 := e.createApp(user2Auth, "b1-user2")
	b2 := e.createApp(user2Auth, "b2-user2-ungrouped")
	require.Equal(t, uint(1), a1.ID)
	require.Equal(t, uint(5), b1.ID)

	// ---- create user owned groups -------------------------------------------
	gOps := e.createGroup(adminAuth, "ops")         // id 1
	gData := e.createGroup(adminAuth, "data")       // id 2
	gOverlap := e.createGroup(adminAuth, "overlap") // id 3, overlaps gOps via a1
	gB := e.createGroup(user2Auth, "user2-ops")     // id 4
	require.Equal(t, uint(1), gOps.ID)
	require.Equal(t, uint(4), gB.ID)

	// ---- associations via the group-centric management endpoints ------------
	e.addAppToGroup(adminAuth, gOps.ID, a1.ID)
	e.addAppToGroup(adminAuth, gOps.ID, a2.ID)
	e.addAppToGroup(adminAuth, gData.ID, a3.ID)
	e.addAppToGroup(adminAuth, gOverlap.ID, a1.ID) // a1 is in two overlapping groups
	e.addAppToGroup(user2Auth, gB.ID, b1.ID)

	// ---- send one copy of each message through the original app tokens -------
	a1IDs := e.sendMessages(a1.Token, 7, "a1")
	a2IDs := e.sendMessages(a2.Token, 5, "a2")
	a3IDs := e.sendMessages(a3.Token, 4, "a3")
	a4IDs := e.sendMessages(a4.Token, 3, "a4")
	b1IDs := e.sendMessages(b1.Token, 4, "b1")
	b2IDs := e.sendMessages(b2.Token, 2, "b2")

	opsWant := descIDs(a1IDs, a2IDs)                // gOps = a1 + a2 (12)
	dataWant := descIDs(a3IDs)                      // gData = a3 (4)
	overlapWant := descIDs(a1IDs)                   // gOverlap = a1 (7)
	allAWant := descIDs(a1IDs, a2IDs, a3IDs, a4IDs) // all user-1 apps (19)
	bGroupWant := descIDs(b1IDs)                    // user2 gB = b1 (4)
	allBWant := descIDs(b1IDs, b2IDs)               // all user-2 apps (6)

	// ---- phase 1: initial visibility and pagination boundaries ---------------
	// gOps with limit 3 -> exact chunks of 3 across 4 pages.
	pages := e.walkMessagePages(adminAuth, fmt.Sprintf("limit=3&group=%d", gOps.ID))
	assertPagesMatch(t, pages, opsWant, 3)

	// gOverlap (shared app a1) with limit 3 -> 3 + 3 + 1.
	pages = e.walkMessagePages(adminAuth, fmt.Sprintf("limit=3&group=%d", gOverlap.ID))
	assertPagesMatch(t, pages, overlapWant, 3)

	// gData with limit 3 -> 3 + 1.
	pages = e.walkMessagePages(adminAuth, fmt.Sprintf("limit=3&group=%d", gData.ID))
	assertPagesMatch(t, pages, dataWant, 3)

	// Union of the two overlapping groups must not duplicate the shared a1
	// messages and must equal the gOps set.
	pages = e.walkMessagePages(adminAuth, fmt.Sprintf("limit=200&group=%d&group=%d", gOps.ID, gOverlap.ID))
	unionIDs := flattenPages(pages)
	assert.Equal(t, opsWant, unionIDs)
	assert.Len(t, uniqueIDs(unionIDs), len(unionIDs))

	// Legacy (no group parameter) behavior is unchanged: all 19 user-1
	// messages, paged at limit 5 -> 5 + 5 + 5 + 4.
	pages = e.walkMessagePages(adminAuth, "limit=5")
	assertPagesMatch(t, pages, allAWant, 5)

	// User 2 sees only their own messages through their group and legacy list.
	pages = e.walkMessagePages(user2Auth, fmt.Sprintf("limit=2&group=%d", gB.ID))
	assertPagesMatch(t, pages, bGroupWant, 2)
	pages = e.walkMessagePages(user2Auth, "limit=4")
	assertPagesMatch(t, pages, allBWant, 4)

	// ---- cross-user group ids must not be usable ------------------------------
	assert.Equal(t, http.StatusNotFound, e.status("GET", fmt.Sprintf("/message?group=%d", gOps.ID), nil, user2Auth))
	assert.Equal(t, http.StatusNotFound, e.status("GET", fmt.Sprintf("/message?groupId=%d", gOps.ID), nil, user2Auth))
	assert.Equal(t, http.StatusNotFound, e.status("GET", fmt.Sprintf("/group/%d", gOps.ID), nil, user2Auth))
	assert.Equal(t, http.StatusNotFound, e.status("PUT", fmt.Sprintf("/group/%d/application/%d", gOps.ID, b1.ID), map[string]any{}, user2Auth))
	// User 2 cannot move their app into user 1's group via the app-centric API.
	assert.Equal(t, http.StatusNotFound, e.status("PUT", fmt.Sprintf("/application/%d/groups", b1.ID),
		map[string]any{"groupIds": []uint{gOps.ID}}, user2Auth))
	// User 1 cannot query user 2's group either.
	assert.Equal(t, http.StatusNotFound, e.status("GET", fmt.Sprintf("/message?group=%d", gB.ID), nil, adminAuth))
	assert.Equal(t, http.StatusNotFound, e.status("GET", fmt.Sprintf("/group/%d", gB.ID), nil, adminAuth))

	// Failed cross-user attempts changed nothing.
	gOpsAfterAttack := e.getGroup(adminAuth, gOps.ID)
	assert.ElementsMatch(t, []uint{a1.ID, a2.ID}, gOpsAfterAttack.AppIDs)
	gBAfterAttack := e.getGroup(user2Auth, gB.ID)
	assert.ElementsMatch(t, []uint{b1.ID}, gBAfterAttack.AppIDs)

	// Malformed group ids are bad requests, not silently unfiltered lists.
	assert.Equal(t, http.StatusBadRequest, e.status("GET", "/message?group=abc", nil, adminAuth))
	assert.Equal(t, http.StatusBadRequest, e.status("GET", "/message?group=0", nil, adminAuth))

	// ---- phase 2: move a2 from gOps to gData ---------------------------------
	res := e.do("PUT", fmt.Sprintf("/application/%d/groups", a2.ID),
		map[string]any{"groupIds": []uint{gData.ID}}, adminAuth)
	require.Equal(t, http.StatusOK, res.StatusCode, "move app groups: %s", res.Body)
	movedApp := &model.Application{}
	require.NoError(t, json.Unmarshal(res.Body, movedApp))
	assert.Equal(t, []uint{gData.ID}, movedApp.GroupIDs)

	// gOps now contains only a1 -> its visible ids and page boundaries change
	// immediately (limit 3 -> 3 + 3 + 1).
	pages = e.walkMessagePages(adminAuth, fmt.Sprintf("limit=3&group=%d", gOps.ID))
	assertPagesMatch(t, pages, overlapWant, 3) // overlapWant == desc(a1IDs)

	// gData now contains a3 + a2 -> 9 ids, limit 3 -> three full pages.
	dataAfterMoveWant := descIDs(a3IDs, a2IDs)
	pages = e.walkMessagePages(adminAuth, fmt.Sprintf("limit=3&group=%d", gData.ID))
	assertPagesMatch(t, pages, dataAfterMoveWant, 3)

	// gOverlap is unaffected by the move.
	pages = e.walkMessagePages(adminAuth, fmt.Sprintf("limit=200&group=%d", gOverlap.ID))
	assert.Equal(t, overlapWant, flattenPages(pages))

	// The unfiltered list still contains all 19 messages (one copy, same app
	// permissions); paging at limit 7 -> 7 + 7 + 5.
	pages = e.walkMessagePages(adminAuth, "limit=7")
	assertPagesMatch(t, pages, allAWant, 7)

	// Database truth: user 1 still has exactly the 19 stored messages.
	u1Messages, err := db.GetMessagesByUser(1)
	require.NoError(t, err)
	assert.Len(t, u1Messages, 19)

	// ---- phase 3: delete gData -----------------------------------------------
	assert.Equal(t, http.StatusOK, e.status("DELETE", fmt.Sprintf("/group/%d", gData.ID), nil, adminAuth))
	// The deleted group can no longer be queried.
	assert.Equal(t, http.StatusNotFound, e.status("GET", fmt.Sprintf("/message?group=%d", gData.ID), nil, adminAuth))
	assert.Equal(t, http.StatusNotFound, e.status("GET", fmt.Sprintf("/group/%d", gData.ID), nil, adminAuth))

	// Group listing now has only gOps and gOverlap with correct memberships.
	groups := e.listGroups(adminAuth)
	groupByID := map[uint]*model.ApplicationGroup{}
	for _, grp := range groups {
		groupByID[grp.ID] = grp
	}
	assert.ElementsMatch(t, []uint{gOps.ID, gOverlap.ID}, keysOfGroups(groupByID))
	assert.ElementsMatch(t, []uint{a1.ID}, groupByID[gOps.ID].AppIDs)
	assert.ElementsMatch(t, []uint{a1.ID}, groupByID[gOverlap.ID].AppIDs)
	assert.Equal(t, 1, groupByID[gOps.ID].AppCount)

	// Application listing reflects the removed associations (a2/a3 detached,
	// a1 still in gOps + gOverlap).
	apps := e.listApplications(adminAuth)
	appGroupMap := map[uint][]uint{}
	for _, app := range apps {
		appGroupMap[app.ID] = app.GroupIDs
	}
	assert.ElementsMatch(t, []uint{gOps.ID, gOverlap.ID}, appGroupMap[a1.ID])
	assert.Empty(t, appGroupMap[a2.ID], "moved app a2 should have no group ids after gData deletion")
	assert.Empty(t, appGroupMap[a3.ID])
	assert.Empty(t, appGroupMap[a4.ID])

	// Legacy list is still complete after group deletion.
	pages = e.walkMessagePages(adminAuth, "limit=200")
	assert.Equal(t, allAWant, flattenPages(pages))

	// Original application permissions keep working: a3's token still posts,
	// and the per-application history endpoint returns the new message.
	newID := e.sendMessages(a3.Token, 1, "a3-after-delete")[0]
	assert.Greater(t, newID, uint(25))
	appMsgs := e.listAppMessages(adminAuth, a3.ID)
	appMsgIDs := make([]uint, 0, len(appMsgs))
	for _, m := range appMsgs {
		appMsgIDs = append(appMsgIDs, m.ID)
	}
	assert.Contains(t, appMsgIDs, newID)
	for _, id := range a3IDs {
		assert.Contains(t, appMsgIDs, id)
	}
	// The new message shows up in the legacy user list immediately (total 20).
	pages = e.walkMessagePages(adminAuth, "limit=200")
	allAAfter := flattenPages(pages)
	assert.Len(t, allAAfter, 20)
	assert.Contains(t, allAAfter, newID)
	u1Messages, err = db.GetMessagesByUser(1)
	require.NoError(t, err)
	assert.Len(t, u1Messages, 20)

	// gOps visibility is unchanged by the gData deletion and the new a3
	// message (a3 is not in gOps).
	pages = e.walkMessagePages(adminAuth, fmt.Sprintf("limit=200&group=%d", gOps.ID))
	assert.Equal(t, overlapWant, flattenPages(pages))

	// ---- phase 4: delete the overlapping group gOverlap -----------------------
	assert.Equal(t, http.StatusOK, e.status("DELETE", fmt.Sprintf("/group/%d", gOverlap.ID), nil, adminAuth))
	assert.Equal(t, http.StatusNotFound, e.status("GET", fmt.Sprintf("/group/%d", gOverlap.ID), nil, adminAuth))
	pages = e.walkMessagePages(adminAuth, fmt.Sprintf("limit=3&group=%d", gOps.ID))
	assertPagesMatch(t, pages, overlapWant, 3)
	apps = e.listApplications(adminAuth)
	for _, app := range apps {
		if app.ID == a1.ID {
			assert.ElementsMatch(t, []uint{gOps.ID}, app.GroupIDs)
		}
	}

	// User 2's world is untouched by all of user 1's group operations.
	pages = e.walkMessagePages(user2Auth, "limit=200")
	assert.Equal(t, allBWant, flattenPages(pages))
	pages = e.walkMessagePages(user2Auth, fmt.Sprintf("limit=200&group=%d", gB.ID))
	assert.Equal(t, bGroupWant, flattenPages(pages))
	bGroups := e.listGroups(user2Auth)
	require.Len(t, bGroups, 1)
	assert.Equal(t, gB.ID, bGroups[0].ID)
	assert.ElementsMatch(t, []uint{b1.ID}, bGroups[0].AppIDs)

	// Every message was stored exactly once: 25 original + 1 after deletion.
	var totalMessages int64
	require.NoError(t, db.DB.Model(&model.Message{}).Count(&totalMessages).Error)
	assert.Equal(t, int64(26), totalMessages)
}

// ---------------------------------------------------------------------------
// tiny HTTP helpers for the scenario test
// ---------------------------------------------------------------------------

type e2eClient struct {
	t    *testing.T
	base string
	http *http.Client
}

func withKey(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("X-Gotify-Key", token) }
}

type e2eResponse struct {
	StatusCode int
	Body       []byte
}

func (e *e2eClient) do(method, path string, body any, auth func(*http.Request)) *e2eResponse {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(e.t, err)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, e.base+path, reader)
	require.NoError(e.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth != nil {
		auth(req)
	}
	res, err := e.http.Do(req)
	require.NoError(e.t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	require.NoError(e.t, err)
	return &e2eResponse{StatusCode: res.StatusCode, Body: data}
}

func (e *e2eClient) status(method, path string, body any, auth func(*http.Request)) int {
	return e.do(method, path, body, auth).StatusCode
}

func (e *e2eClient) createApp(auth func(*http.Request), name string) *model.Application {
	res := e.do(http.MethodPost, "/application", map[string]string{"name": name}, auth)
	require.Equal(e.t, http.StatusOK, res.StatusCode, "create app %s: %s", name, res.Body)
	app := &model.Application{}
	require.NoError(e.t, json.Unmarshal(res.Body, app))
	return app
}

func (e *e2eClient) createGroup(auth func(*http.Request), name string) *model.ApplicationGroup {
	res := e.do(http.MethodPost, "/group", map[string]string{"name": name}, auth)
	require.Equal(e.t, http.StatusOK, res.StatusCode, "create group %s: %s", name, res.Body)
	group := &model.ApplicationGroup{}
	require.NoError(e.t, json.Unmarshal(res.Body, group))
	return group
}

func (e *e2eClient) addAppToGroup(auth func(*http.Request), groupID, appID uint) {
	res := e.do(http.MethodPut, fmt.Sprintf("/group/%d/application/%d", groupID, appID), map[string]any{}, auth)
	require.Equal(e.t, http.StatusOK, res.StatusCode, "add app %d to group %d: %s", appID, groupID, res.Body)
}

func (e *e2eClient) getGroup(auth func(*http.Request), id uint) *model.ApplicationGroup {
	res := e.do(http.MethodGet, fmt.Sprintf("/group/%d", id), nil, auth)
	require.Equal(e.t, http.StatusOK, res.StatusCode, "get group %d: %s", id, res.Body)
	group := &model.ApplicationGroup{}
	require.NoError(e.t, json.Unmarshal(res.Body, group))
	return group
}

func (e *e2eClient) listGroups(auth func(*http.Request)) []*model.ApplicationGroup {
	res := e.do(http.MethodGet, "/group", nil, auth)
	require.Equal(e.t, http.StatusOK, res.StatusCode, "list groups: %s", res.Body)
	var groups []*model.ApplicationGroup
	require.NoError(e.t, json.Unmarshal(res.Body, &groups))
	return groups
}

func (e *e2eClient) listApplications(auth func(*http.Request)) []*model.Application {
	res := e.do(http.MethodGet, "/application", nil, auth)
	require.Equal(e.t, http.StatusOK, res.StatusCode, "list applications: %s", res.Body)
	var apps []*model.Application
	require.NoError(e.t, json.Unmarshal(res.Body, &apps))
	return apps
}

func (e *e2eClient) listAppMessages(auth func(*http.Request), appID uint) []*model.MessageExternal {
	res := e.do(http.MethodGet, fmt.Sprintf("/application/%d/message?limit=200", appID), nil, auth)
	require.Equal(e.t, http.StatusOK, res.StatusCode, "list app messages: %s", res.Body)
	paged := &model.PagedMessages{}
	require.NoError(e.t, json.Unmarshal(res.Body, paged))
	return paged.Messages
}

func (e *e2eClient) sendMessages(token string, count int, label string) []uint {
	e.t.Helper()
	ids := make([]uint, 0, count)
	for i := 1; i <= count; i++ {
		text := fmt.Sprintf("%s message %d", label, i)
		res := e.do(http.MethodPost, "/message", map[string]string{"message": text, "title": text}, withKey(token))
		require.Equal(e.t, http.StatusOK, res.StatusCode, "send %s#%d: %s", label, i, res.Body)
		msg := &model.MessageExternal{}
		require.NoError(e.t, json.Unmarshal(res.Body, msg))
		ids = append(ids, msg.ID)
	}
	return ids
}

// walkMessagePages follows the paging next links and returns the id list of
// every page in response order.
func (e *e2eClient) walkMessagePages(auth func(*http.Request), rawQuery string) [][]uint {
	e.t.Helper()
	var pages [][]uint
	path := "/message?" + rawQuery
	for {
		res := e.do(http.MethodGet, path, nil, auth)
		require.Equal(e.t, http.StatusOK, res.StatusCode, "get messages %s: %s", path, res.Body)
		paged := &model.PagedMessages{}
		require.NoError(e.t, json.Unmarshal(res.Body, paged))
		page := make([]uint, 0, len(paged.Messages))
		for _, msg := range paged.Messages {
			page = append(page, msg.ID)
		}
		pages = append(pages, page)
		if paged.Paging.Next == "" {
			break
		}
		path = paged.Paging.Next
	}
	return pages
}

func flattenPages(pages [][]uint) []uint {
	var all []uint
	for _, page := range pages {
		all = append(all, page...)
	}
	return all
}

func descIDs(groups ...[]uint) []uint {
	var all []uint
	for _, g := range groups {
		all = append(all, g...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] > all[j] })
	return all
}

func uniqueIDs(ids []uint) map[uint]struct{} {
	set := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func keysOfGroups(m map[uint]*model.ApplicationGroup) []uint {
	keys := make([]uint, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

// assertPagesMatch verifies that walking with the given page limit yields the
// expected descending id sequence split into exact limit-sized chunks (the
// final page may be shorter).
func assertPagesMatch(t *testing.T, pages [][]uint, want []uint, limit int) {
	t.Helper()
	got := flattenPages(pages)
	assert.Equal(t, want, got, "visible message id sequence mismatch")
	offset := 0
	for pageIdx, page := range pages {
		remaining := len(want) - offset
		wantLen := limit
		if remaining < limit {
			wantLen = remaining
		}
		require.Equal(t, wantLen, len(page), "page %d size mismatch (limit=%d)", pageIdx, limit)
		assert.Equal(t, want[offset:offset+wantLen], page, "page %d ids mismatch", pageIdx)
		offset += len(page)
	}
	assert.Equal(t, len(want), offset)
}
