package database

import (
	"fmt"
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newGroupTestDB(t *testing.T) *GormDatabase {
	t.Helper()
	db, err := New("sqlite3", fmt.Sprintf("file:group_%s?mode=memory&cache=shared", fmt.Sprint(time.Now().UnixNano())), "admin", "pw", 5, true, fixedNow)
	require.NoError(t, err)
	t.Cleanup(db.Close)
	return db
}

// seedGroupScenario builds two users with overlapping groups and returns the
// created ids and message ids. User 1 (id 1, the default admin) owns groups
// gOps (a1,a2), gData (a3), gOverlap (a1) — gOps and gOverlap overlap through
// a1. User 2 (id 2) owns gB (b1). Message ids are explicit and globally
// interleaved across the two users.
func seedGroupScenario(t *testing.T, db *GormDatabase) (u1, u2, gOps, gData, gOverlap, gB, a1, a2, a3, a4, b1, b2 uint, u1Msgs, u2Msgs []uint) {
	t.Helper()
	u1 = 1 // default admin created by New(createDefaultUserIfNotExist=true)
	require.NoError(t, db.CreateUser(&model.User{ID: 2, Name: "user2"}))
	u2 = 2

	mkApp := func(id, userID uint, token, name string) uint {
		app := &model.Application{ID: id, UserID: userID, Token: token, Name: name}
		require.NoError(t, db.CreateApplication(app))
		return app.ID
	}
	a1 = mkApp(10, u1, "Aapp1", "a1")
	a2 = mkApp(11, u1, "Aapp2", "a2")
	a3 = mkApp(12, u1, "Aapp3", "a3")
	a4 = mkApp(13, u1, "Aapp4", "a4")
	b1 = mkApp(20, u2, "Bapp1", "b1")
	b2 = mkApp(21, u2, "Bapp2", "b2")

	mkGroup := func(id, userID uint, name string) uint {
		g := &model.ApplicationGroup{ID: id, UserID: userID, Name: name}
		require.NoError(t, db.CreateApplicationGroup(g))
		return g.ID
	}
	gOps = mkGroup(100, u1, "ops")
	gData = mkGroup(101, u1, "data")
	gOverlap = mkGroup(102, u1, "overlap")
	gB = mkGroup(200, u2, "b-group")

	require.NoError(t, db.AddApplicationToGroup(gOps, a1))
	require.NoError(t, db.AddApplicationToGroup(gOps, a2))
	require.NoError(t, db.AddApplicationToGroup(gData, a3))
	require.NoError(t, db.AddApplicationToGroup(gOverlap, a1))
	require.NoError(t, db.AddApplicationToGroup(gB, b1))

	mkMsg := func(id, appID uint) uint {
		require.NoError(t, db.CreateMessage(&model.Message{ID: id, ApplicationID: appID, Message: fmt.Sprintf("m%d", id), Date: fixedNow()}))
		return id
	}
	// a1: ids 1..7 ; a2: 11..15 ; a3: 21..24 ; a4: 31..33
	for i := uint(1); i <= 7; i++ {
		u1Msgs = append(u1Msgs, mkMsg(i, a1))
	}
	for i := uint(11); i <= 15; i++ {
		u1Msgs = append(u1Msgs, mkMsg(i, a2))
	}
	for i := uint(21); i <= 24; i++ {
		u1Msgs = append(u1Msgs, mkMsg(i, a3))
	}
	for i := uint(31); i <= 33; i++ {
		u1Msgs = append(u1Msgs, mkMsg(i, a4))
	}
	// b1: 41..44 ; b2: 51..52
	for i := uint(41); i <= 44; i++ {
		u2Msgs = append(u2Msgs, mkMsg(i, b1))
	}
	for i := uint(51); i <= 52; i++ {
		u2Msgs = append(u2Msgs, mkMsg(i, b2))
	}
	return u1, u2, gOps, gData, gOverlap, gB, a1, a2, a3, a4, b1, b2, u1Msgs, u2Msgs
}

func messageIDs(msgs []*model.Message) []uint {
	ids := make([]uint, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestApplicationGroup_CRUDAndOwnership(t *testing.T) {
	db := newGroupTestDB(t)
	g := &model.ApplicationGroup{Name: "ops", UserID: 1}
	require.NoError(t, db.CreateApplicationGroup(g))
	assert.NotZero(t, g.ID)

	got, err := db.GetApplicationGroupByID(g.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "ops", got.Name)
	assert.Equal(t, uint(1), got.UserID)

	// duplicate name for the same user violates the unique index
	dup := &model.ApplicationGroup{Name: "ops", UserID: 1}
	assert.Error(t, db.CreateApplicationGroup(dup))

	// the same name is allowed for another user
	other := &model.ApplicationGroup{Name: "ops", UserID: 2}
	require.NoError(t, db.CreateApplicationGroup(other))

	groups, err := db.GetApplicationGroupsByUser(1)
	require.NoError(t, err)
	assert.Len(t, groups, 1)
	assert.Equal(t, g.ID, groups[0].ID)

	got.Name = "operations"
	require.NoError(t, db.UpdateApplicationGroup(got))
	got2, err := db.GetApplicationGroupByID(g.ID)
	require.NoError(t, err)
	assert.Equal(t, "operations", got2.Name)

	// deleting a group removes associations but the application survives
	app := &model.Application{ID: 77, UserID: 1, Token: "A77", Name: "a77"}
	require.NoError(t, db.CreateApplication(app))
	require.NoError(t, db.AddApplicationToGroup(g.ID, app.ID))
	appIDs, err := db.GetApplicationIDsByGroup(g.ID)
	require.NoError(t, err)
	assert.Equal(t, []uint{77}, appIDs)

	require.NoError(t, db.DeleteApplicationGroupByID(g.ID))
	missing, err := db.GetApplicationGroupByID(g.ID)
	require.NoError(t, err)
	assert.Nil(t, missing)
	appIDs, err = db.GetApplicationIDsByGroup(g.ID)
	require.NoError(t, err)
	assert.Empty(t, appIDs)
	appStill, err := db.GetApplicationByID(77)
	require.NoError(t, err)
	require.NotNil(t, appStill)
}

func TestApplicationGroup_MembershipLookupsAndReplace(t *testing.T) {
	db := newGroupTestDB(t)
	_, _, gOps, gData, gOverlap, gB, a1, a2, a3, _, b1, _, _, _ := seedGroupScenario(t, db)

	// a1 belongs to gOps(100) and gOverlap(102) — overlapping groups.
	ids, err := db.GetGroupIDsByApplication(a1)
	require.NoError(t, err)
	assert.Equal(t, []uint{gOps, gOverlap}, ids)

	mapping, err := db.GetGroupIDsByApplications([]uint{a1, a2, a3, b1})
	require.NoError(t, err)
	assert.Equal(t, []uint{gOps, gOverlap}, mapping[a1])
	assert.Equal(t, []uint{gOps}, mapping[a2])
	assert.Equal(t, []uint{gData}, mapping[a3])
	assert.Equal(t, []uint{gB}, mapping[b1])

	memberships, err := db.GetApplicationGroupMembershipsByUser(1)
	require.NoError(t, err)
	assert.Len(t, memberships, 4) // gOps: a1,a2 ; gData: a3 ; gOverlap: a1

	// Move a2 from gOps to gData: replace its full membership set.
	require.NoError(t, db.SetApplicationGroups(a2, []uint{gData}))
	ids, err = db.GetGroupIDsByApplication(a2)
	require.NoError(t, err)
	assert.Equal(t, []uint{gData}, ids)
	opsApps, err := db.GetApplicationIDsByGroup(gOps)
	require.NoError(t, err)
	assert.Equal(t, []uint{a1}, opsApps)
	dataApps, err := db.GetApplicationIDsByGroup(gData)
	require.NoError(t, err)
	assert.ElementsMatch(t, []uint{a3, a2}, dataApps)

	// Setting the same set again is idempotent and keeps one row per pair.
	require.NoError(t, db.SetApplicationGroups(a2, []uint{gData, gData}))
	dataApps, err = db.GetApplicationIDsByGroup(gData)
	require.NoError(t, err)
	assert.ElementsMatch(t, []uint{a3, a2}, dataApps)

	// Clearing all groups detaches the app.
	require.NoError(t, db.SetApplicationGroups(a3, nil))
	ids, err = db.GetGroupIDsByApplication(a3)
	require.NoError(t, err)
	assert.Empty(t, ids)
	dataApps, err = db.GetApplicationIDsByGroup(gData)
	require.NoError(t, err)
	assert.Equal(t, []uint{a2}, dataApps)

	// Removing a single association leaves the group itself intact.
	require.NoError(t, db.RemoveApplicationFromGroup(gOverlap, a1))
	overlapApps, err := db.GetApplicationIDsByGroup(gOverlap)
	require.NoError(t, err)
	assert.Empty(t, overlapApps)
	opsApps, err = db.GetApplicationIDsByGroup(gOps)
	require.NoError(t, err)
	assert.Equal(t, []uint{a1}, opsApps)
}

func TestApplicationGroup_FilteredMessages_OverlapDedupAndIsolation(t *testing.T) {
	db := newGroupTestDB(t)
	u1, u2, gOps, gData, gOverlap, gB, _, _, _, a4, _, _, u1Msgs, u2Msgs := seedGroupScenario(t, db)

	// gOps covers a1 (ids 1..7) and a2 (11..15), newest first.
	got, err := db.GetMessagesByUserGroupSince(u1, []uint{gOps}, 200, 0)
	require.NoError(t, err)
	assert.Equal(t, []uint{15, 14, 13, 12, 11, 7, 6, 5, 4, 3, 2, 1}, messageIDs(got))

	// gOverlap covers only a1's messages.
	got, err = db.GetMessagesByUserGroupSince(u1, []uint{gOverlap}, 200, 0)
	require.NoError(t, err)
	assert.Equal(t, []uint{7, 6, 5, 4, 3, 2, 1}, messageIDs(got))

	// Union of overlapping groups gOps + gOverlap must return each message
	// exactly once (a1 is shared by both groups).
	got, err = db.GetMessagesByUserGroupSince(u1, []uint{gOps, gOverlap}, 200, 0)
	require.NoError(t, err)
	ids := messageIDs(got)
	assert.Len(t, ids, 12)
	assert.Equal(t, []uint{15, 14, 13, 12, 11, 7, 6, 5, 4, 3, 2, 1}, ids)
	seen := map[uint]int{}
	for _, id := range ids {
		seen[id]++
	}
	for id, count := range seen {
		assert.Equal(t, 1, count, "message %d must appear exactly once", id)
	}

	// gData covers a3 (21..24).
	got, err = db.GetMessagesByUserGroupSince(u1, []uint{gData}, 200, 0)
	require.NoError(t, err)
	assert.Equal(t, []uint{24, 23, 22, 21}, messageIDs(got))

	// Legacy user query is unchanged and covers every app of user 1.
	all, err := db.GetMessagesByUserSince(u1, 200, 0)
	require.NoError(t, err)
	assert.Len(t, all, len(u1Msgs))
	for _, id := range u1Msgs {
		found := false
		for _, m := range all {
			if m.ID == id {
				found = true
			}
		}
		assert.True(t, found, "user 1 message %d missing from legacy list", id)
	}
	// a4 is ungrouped: its messages are absent from every group filter but
	// present in the legacy list.
	legacyIDs := messageIDs(all)
	assert.Contains(t, legacyIDs, uint(33))
	for _, g := range []uint{gOps, gData, gOverlap} {
		filtered, err := db.GetMessagesByUserGroupSince(u1, []uint{g}, 200, 0)
		require.NoError(t, err)
		for _, m := range filtered {
			assert.NotEqual(t, a4, m.ApplicationID)
		}
	}

	// Cross-user isolation at the SQL layer: querying user 2 with user 1's
	// group ids must return nothing because the join constrains g.user_id.
	cross, err := db.GetMessagesByUserGroupSince(u2, []uint{gOps, gData, gOverlap}, 200, 0)
	require.NoError(t, err)
	assert.Empty(t, cross)

	// User 2's own group only sees b1 (41..44), never b2 (51..52, ungrouped).
	got, err = db.GetMessagesByUserGroupSince(u2, []uint{gB}, 200, 0)
	require.NoError(t, err)
	assert.Equal(t, []uint{44, 43, 42, 41}, messageIDs(got))
	all2, err := db.GetMessagesByUserSince(u2, 200, 0)
	require.NoError(t, err)
	assert.ElementsMatch(t, u2Msgs, messageIDs(all2))
}

func TestApplicationGroup_FilteredMessages_PaginationBoundary(t *testing.T) {
	db := newGroupTestDB(t)
	u1, _, gOps, _, _, _, _, a2, _, _, _, _, _, _ := seedGroupScenario(t, db)

	// gOps contains a1 (7 msgs) + a2 (5 msgs) = 12 messages:
	// order desc: 15,14,13,12,11 (a2), 7,6,5,4,3,2,1 (a1).
	const limit = 5
	var walked []uint
	since := uint(0)
	pages := 0
	for {
		msgs, err := db.GetMessagesByUserGroupSince(u1, []uint{gOps}, limit+1, since)
		require.NoError(t, err)
		pages++
		if len(msgs) > limit {
			page := msgs[:limit]
			walked = append(walked, messageIDs(page)...)
			since = page[len(page)-1].ID
		} else {
			walked = append(walked, messageIDs(msgs)...)
			break
		}
	}
	assert.Equal(t, 3, pages) // 5 + 5 + 2
	assert.Equal(t, []uint{15, 14, 13, 12, 11, 7, 6, 5, 4, 3, 2, 1}, walked)
	assert.Len(t, walked, 12)
	unique := map[uint]struct{}{}
	for _, id := range walked {
		if _, dup := unique[id]; dup {
			t.Fatalf("duplicate message id %d while paging", id)
		}
		unique[id] = struct{}{}
	}

	// Moving a2 out of gOps changes the filtered total immediately: paging
	// the same group again yields exactly a1's 7 messages with boundary 3+3+1.
	require.NoError(t, db.SetApplicationGroups(a2, nil))
	walked = nil
	since = 0
	pages = 0
	for {
		msgs, err := db.GetMessagesByUserGroupSince(u1, []uint{gOps}, limit+1, since)
		require.NoError(t, err)
		pages++
		if len(msgs) > limit {
			page := msgs[:limit]
			walked = append(walked, messageIDs(page)...)
			since = page[len(page)-1].ID
		} else {
			walked = append(walked, messageIDs(msgs)...)
			break
		}
	}
	assert.Equal(t, 2, pages) // 5 (7 fetched, +1 trims) + 2 remaining
	assert.Equal(t, []uint{7, 6, 5, 4, 3, 2, 1}, walked)
}

func TestApplicationGroup_DeleteGroup_KeepsMessagesAndApps(t *testing.T) {
	db := newGroupTestDB(t)
	u1, _, gOps, gData, _, _, a1, a2, a3, _, _, _, u1Msgs, _ := seedGroupScenario(t, db)

	// Move a2 into gData, then delete gData: its associations vanish but
	// a2/a3 and all their messages remain.
	require.NoError(t, db.SetApplicationGroups(a2, []uint{gData}))
	require.NoError(t, db.DeleteApplicationGroupByID(gData))

	g, err := db.GetApplicationGroupByID(gData)
	require.NoError(t, err)
	assert.Nil(t, g)
	dataApps, err := db.GetApplicationIDsByGroup(gData)
	require.NoError(t, err)
	assert.Empty(t, dataApps)

	for _, appID := range []uint{a2, a3} {
		app, err := db.GetApplicationByID(appID)
		require.NoError(t, err)
		require.NotNil(t, app)
		msgs, err := db.GetMessagesByApplication(appID)
		require.NoError(t, err)
		assert.NotEmpty(t, msgs, "messages of app %d must survive group deletion", appID)
	}

	// Legacy user list still contains every original message exactly once.
	all, err := db.GetMessagesByUserSince(u1, 500, 0)
	require.NoError(t, err)
	assert.Len(t, all, len(u1Msgs))

	// gOps (with a1) is unaffected and still filters its 12? no: a2 was moved
	// out earlier in this test, so gOps only has a1 -> 7 messages.
	filtered, err := db.GetMessagesByUserGroupSince(u1, []uint{gOps}, 200, 0)
	require.NoError(t, err)
	assert.Equal(t, []uint{7, 6, 5, 4, 3, 2, 1}, messageIDs(filtered))
	_ = a1
}

func TestApplicationGroup_DeleteApplication_CleansMemberships(t *testing.T) {
	db := newGroupTestDB(t)
	_, _, gOps, _, gOverlap, _, a1, _, _, _, _, _, _, _ := seedGroupScenario(t, db)

	require.NoError(t, db.DeleteApplicationByID(a1))

	opsApps, err := db.GetApplicationIDsByGroup(gOps)
	require.NoError(t, err)
	assert.NotContains(t, opsApps, a1)
	overlapApps, err := db.GetApplicationIDsByGroup(gOverlap)
	require.NoError(t, err)
	assert.NotContains(t, overlapApps, a1)

	// The groups themselves remain.
	for _, gid := range []uint{gOps, gOverlap} {
		g, err := db.GetApplicationGroupByID(gid)
		require.NoError(t, err)
		assert.NotNil(t, g)
	}
}
