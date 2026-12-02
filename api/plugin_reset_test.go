package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/plugin"
	"github.com/gotify/server/v3/plugin/compat"
	"github.com/gotify/server/v3/plugin/testing/mock"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
	"gopkg.in/yaml.v3"
)

const (
	resetLegacyPath  = "legacy.example.com/moved-plugin"
	resetReplacePath = "example.com/reset/same-name-plugin"
)

// PluginResetSuite verifies the owner/admin plugin configuration reset
// (preview + explicit confirm) including the four acceptance scenarios:
// missing plugin, loaded/running plugin, same-name replacement and database
// failure injection.
type PluginResetSuite struct {
	suite.Suite
	db      *testdb.Database
	a       *PluginAPI
	manager *plugin.Manager
}

func TestPluginResetSuite(t *testing.T) {
	suite.Run(t, new(PluginResetSuite))
}

func (s *PluginResetSuite) SetupTest() {
	mode.Set(mode.TestDev)
	s.db = testdb.NewDB(s.T())

	manager, err := plugin.NewManager(s.db, "", nil, s)
	s.Require().NoError(err)
	s.manager = manager
	s.a = &PluginAPI{DB: s.db, Manager: manager, Notifier: s}

	s.Require().NoError(manager.LoadPlugin(new(mock.Plugin)))

	s.db.User(1)
	s.db.User(2)
	s.db.AdminUser(9)
	s.Require().NoError(manager.InitializeForUserID(1))
	s.Require().NoError(manager.InitializeForUserID(2))
}

func (s *PluginResetSuite) TearDownTest() {
	s.db.Close()
}

// Notify implements plugin.Notifier; the reset tests only need the manager
// message pump to keep running.
func (s *PluginResetSuite) Notify(userID uint, message *model.MessageExternal) {}

func httptestRecorder() *httptest.ResponseRecorder {
	return httptest.NewRecorder()
}

func httptestNewRequest(method, target string, body io.Reader) *http.Request {
	return httptest.NewRequest(method, target, body)
}

func fmtToken(prefix string, id uint) string {
	return fmt.Sprintf("%s-%d", prefix, id)
}

func fmtUint(id uint) string {
	return fmt.Sprintf("%d", id)
}

func (s *PluginResetSuite) callPreview(userID uint, modulePath string) (int, PluginResetPreview) {
	recorder := httptestRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptestNewRequest("GET", "/plugin/reset/preview?modulePath="+url.QueryEscape(modulePath), nil)
	test.WithUser(ctx, userID)
	s.a.ResetPreview(ctx)

	var preview PluginResetPreview
	if recorder.Code == 200 {
		s.Require().NoError(json.Unmarshal(recorder.Body.Bytes(), &preview))
	}
	return recorder.Code, preview
}

func (s *PluginResetSuite) callReset(userID uint, modulePath string, confirm *bool) (int, PluginResetResult, []byte) {
	recorder := httptestRecorder()
	ctx, _ := gin.CreateTestContext(recorder)

	payload := map[string]any{"modulePath": modulePath}
	if confirm != nil {
		payload["confirm"] = *confirm
	}
	raw, err := json.Marshal(payload)
	s.Require().NoError(err)
	ctx.Request = httptestNewRequest("POST", "/plugin/reset", bytes.NewReader(raw))
	ctx.Request.Header.Set("Content-Type", "application/json")
	test.WithUser(ctx, userID)
	s.a.Reset(ctx)

	var result PluginResetResult
	if recorder.Code == 200 {
		s.Require().NoError(json.Unmarshal(recorder.Body.Bytes(), &result))
	}
	return recorder.Code, result, recorder.Body.Bytes()
}

// seedLegacyPlugin creates a plugin configuration + internal application +
// historical messages exactly as they remain in the database after the plugin
// file has been moved away. No manager instance is created for it.
func (s *PluginResetSuite) seedLegacyPlugin(ownerID uint, modulePath string, confID, appID uint, msgIDs []uint, secretConfig, secretStorage []byte) {
	s.Require().NoError(s.db.CreateApplication(&model.Application{
		ID:       appID,
		UserID:   ownerID,
		Token:    fmtToken("legacy-app", appID),
		Name:     "Legacy plugin app " + modulePath,
		Internal: true,
	}))
	for _, msgID := range msgIDs {
		s.Require().NoError(s.db.CreateMessage(&model.Message{
			ID:            msgID,
			ApplicationID: appID,
			Title:         "historical notification",
			Message:       "old message " + fmtUint(msgID),
		}))
	}
	s.Require().NoError(s.db.CreatePluginConf(&model.PluginConf{
		ID:            confID,
		UserID:        ownerID,
		ModulePath:    modulePath,
		Token:         fmtToken("legacy-plugin", confID),
		Enabled:       false,
		Config:        secretConfig,
		Storage:       secretStorage,
		ApplicationID: appID,
	}))
}

func (s *PluginResetSuite) assertLegacyGone(confID, appID uint, msgIDs ...uint) {
	conf, err := s.db.GetPluginConfByID(confID)
	s.Require().NoError(err)
	assert.Nil(s.T(), conf, "plugin conf %d must be deleted", confID)
	app, err := s.db.GetApplicationByID(appID)
	s.Require().NoError(err)
	assert.Nil(s.T(), app, "application %d must be deleted", appID)
	for _, msgID := range msgIDs {
		msg, err := s.db.GetMessageByID(msgID)
		s.Require().NoError(err)
		assert.Nil(s.T(), msg, "message %d must be deleted", msgID)
	}
}

func (s *PluginResetSuite) assertLegacyExists(confID, appID uint, msgIDs ...uint) {
	conf, err := s.db.GetPluginConfByID(confID)
	s.Require().NoError(err)
	s.Require().NotNil(conf, "plugin conf %d must still exist", confID)
	app, err := s.db.GetApplicationByID(appID)
	s.Require().NoError(err)
	s.Require().NotNil(app, "application %d must still exist", appID)
	for _, msgID := range msgIDs {
		msg, err := s.db.GetMessageByID(msgID)
		s.Require().NoError(err)
		s.Require().NotNil(msg, "message %d must still exist", msgID)
	}
}

// TestReset_MissingPlugin covers the "plugin file moved away" scenario:
// the preview reports loaded=false and the stale config/app/messages; owner
// scoping and admin cross-user scope are enforced; explicit confirmation
// cleans atomically while unrelated data survives.
func (s *PluginResetSuite) TestReset_MissingPlugin() {
	secretConfig := []byte("api_key: OLD-SECRET-MISSING-PLUGIN\n")
	secretStorage := []byte("old-storage-secret-missing")

	// User 1 owns the moved plugin; user 2 has a configuration for the same
	// module path (e.g. a second user of the same plugin).
	s.seedLegacyPlugin(1, resetLegacyPath, 1001, 2001, []uint{3001, 3002}, secretConfig, secretStorage)
	s.seedLegacyPlugin(2, resetLegacyPath, 1002, 2002, []uint{3004}, []byte("api_key: USER2-OLD-SECRET\n"), []byte("u2-storage"))

	// Unrelated data that must survive every reset.
	s.Require().NoError(s.db.CreateApplication(&model.Application{
		ID: 300, UserID: 1, Token: "manual-app-token", Name: "My manual app", Internal: false,
	}))
	s.Require().NoError(s.db.CreateMessage(&model.Message{ID: 4003, ApplicationID: 300, Title: "manual", Message: "keep me"}))
	s.Require().NoError(s.db.CreateMessage(&model.Message{ID: 4001, ApplicationID: 1, Title: "mock", Message: "other plugin history"}))
	s.Require().NoError(s.db.CreateMessage(&model.Message{ID: 4002, ApplicationID: 2, Title: "mock2", Message: "other plugin user2 history"}))

	// --- Preview as the owner (user 1) -------------------------------------
	code, preview := s.callPreview(1, resetLegacyPath)
	s.Assert().Equal(200, code)
	s.Assert().Equal(resetLegacyPath, preview.ModulePath)
	s.Assert().False(preview.Loaded, "missing plugin must be reported as not loaded")
	s.Assert().Equal("owner", preview.Scope)
	s.Assert().Equal(uint(1), preview.CallerUserID)
	s.Assert().Equal(1, preview.TotalConfs)
	s.Assert().Equal(1, preview.TotalApplications)
	s.Assert().Equal(int64(2), preview.TotalMessages)
	s.Assert().True(preview.Rules.DeletePluginConfig)
	s.Assert().True(preview.Rules.DeletePluginStorage)
	s.Assert().True(preview.Rules.DeleteInternalApplication)
	s.Assert().True(preview.Rules.DeleteApplicationMessages)
	s.Assert().True(preview.Rules.OtherPluginsUntouched)
	s.Assert().True(preview.Rules.FreshReinstall)

	target := preview.Targets[0]
	s.Assert().Equal(uint(1001), target.PluginConfID)
	s.Assert().Equal(uint(1), target.UserID)
	s.Assert().False(target.InstanceLoaded)
	s.Assert().False(target.Running)
	s.Assert().True(target.HasConfig)
	s.Assert().Greater(target.ConfigBytes, 0)
	s.Assert().True(target.HasStorage)
	s.Assert().Equal(len(secretStorage), target.StorageBytes)
	s.Require().NotNil(target.Application)
	s.Assert().Equal(uint(2001), target.Application.ID)
	s.Assert().Equal(int64(2), target.Application.MessageCount)
	// The preview must never leak secret contents or tokens.
	previewRaw, _ := json.Marshal(preview)
	s.Assert().NotContains(string(previewRaw), "OLD-SECRET-MISSING-PLUGIN")
	s.Assert().NotContains(string(previewRaw), "legacy-plugin-1001")

	// --- Preview as the other owner (user 2) sees only their own conf ------
	code, preview2 := s.callPreview(2, resetLegacyPath)
	s.Assert().Equal(200, code)
	s.Assert().Equal("owner", preview2.Scope)
	s.Require().Len(preview2.Targets, 1)
	s.Assert().Equal(uint(1002), preview2.Targets[0].PluginConfID)

	// --- Preview as an administrator sees all configurations ---------------
	code, adminPreview := s.callPreview(9, resetLegacyPath)
	s.Assert().Equal(200, code)
	s.Assert().Equal("admin", adminPreview.Scope)
	s.Assert().Equal(2, adminPreview.TotalConfs)
	s.Assert().Equal(2, adminPreview.TotalApplications)
	s.Assert().Equal(int64(3), adminPreview.TotalMessages)
	ownerNames := map[uint]string{}
	for _, t := range adminPreview.Targets {
		ownerNames[t.UserID] = t.UserName
	}
	s.Assert().Equal("user1", ownerNames[1])
	s.Assert().Equal("user2", ownerNames[2])

	// --- A user with no matching configuration gets 404 (no enumeration) --
	s.db.User(3)
	code, _ = s.callPreview(3, resetLegacyPath)
	s.Assert().Equal(404, code)

	// --- Explicit confirmation is required --------------------------------
	code, _, _ = s.callReset(1, resetLegacyPath, nil)
	s.Assert().Equal(400, code)
	confirmFalse := false
	code, _, _ = s.callReset(1, resetLegacyPath, &confirmFalse)
	s.Assert().Equal(400, code)
	s.assertLegacyExists(1001, 2001, 3001, 3002)

	// --- A user outside the scope cannot reset ----------------------------
	confirmTrue := true
	code, _, _ = s.callReset(3, resetLegacyPath, &confirmTrue)
	s.Assert().Equal(404, code)
	s.assertLegacyExists(1001, 2001, 3001, 3002)
	s.assertLegacyExists(1002, 2002, 3004)

	// --- Owner reset removes exactly their own data --------------------------
	code, result, body := s.callReset(1, resetLegacyPath, &confirmTrue)
	s.Assert().Equal(200, code, string(body))
	s.Assert().Equal("owner", result.Scope)
	s.Assert().Equal(1, result.DeletedConfs)
	s.Assert().Equal(1, result.DeletedApplications)
	s.Assert().Equal(int64(2), result.DeletedMessages)
	s.Assert().Equal(0, result.StoppedInstances)
	s.Assert().True(result.Verified)
	s.Require().Len(result.Targets, 1)
	s.Assert().Equal(uint(1001), result.Targets[0].PluginConfID)
	s.Assert().True(result.Targets[0].ApplicationDeleted)
	s.Assert().False(result.Targets[0].InstanceStopped)
	s.assertLegacyGone(1001, 2001, 3001, 3002)
	// User 2's data is untouched by the owner-scoped cleanup.
	s.assertLegacyExists(1002, 2002, 3004)

	// The old plugin token can no longer authenticate a webhook.
	oldTokenConf, err := s.db.GetPluginConfByToken("legacy-plugin-1001")
	s.Require().NoError(err)
	s.Assert().Nil(oldTokenConf)

	// --- Administrator reset removes the remaining same-path data ----------
	code, result, body = s.callReset(9, resetLegacyPath, &confirmTrue)
	s.Assert().Equal(200, code, string(body))
	s.Assert().Equal("admin", result.Scope)
	s.Assert().Equal(1, result.DeletedConfs)
	s.Assert().Equal(1, result.DeletedApplications)
	s.Assert().Equal(int64(1), result.DeletedMessages)
	s.Assert().True(result.Verified)
	s.assertLegacyGone(1002, 2002, 3004)

	// A repeat preview/reset finds nothing.
	code, _ = s.callPreview(9, resetLegacyPath)
	s.Assert().Equal(404, code)
	code, _, _ = s.callReset(9, resetLegacyPath, &confirmTrue)
	s.Assert().Equal(404, code)

	// --- Rules verification: other plugins, apps and messages survive -------
	mockConf1, err := s.db.GetPluginConfByUserAndPath(1, mock.ModulePath)
	s.Require().NoError(err)
	s.Require().NotNil(mockConf1)
	s.Assert().True(s.manager.HasInstance(mockConf1.ID), "other plugin instance must remain loaded")
	mockConf2, err := s.db.GetPluginConfByUserAndPath(2, mock.ModulePath)
	s.Require().NoError(err)
	s.Require().NotNil(mockConf2)
	s.Assert().True(s.manager.HasInstance(mockConf2.ID))
	app1, err := s.db.GetApplicationByID(1)
	s.Require().NoError(err)
	s.Assert().NotNil(app1, "other plugin internal app must survive")
	app2, err := s.db.GetApplicationByID(2)
	s.Require().NoError(err)
	s.Assert().NotNil(app2)
	manualApp, err := s.db.GetApplicationByID(300)
	s.Require().NoError(err)
	s.Assert().NotNil(manualApp, "user created application must survive")
	for _, msgID := range []uint{4001, 4002, 4003} {
		msg, err := s.db.GetMessageByID(msgID)
		s.Require().NoError(err)
		s.Assert().NotNil(msg, "unrelated historical message %d must survive", msgID)
	}
}

// TestReset_LoadedRunningPlugin covers the "plugin is currently loaded and
// running" scenario: the instance is safely disabled and detached, while the
// other user's plugin keeps running and delivering messages.
func (s *PluginResetSuite) TestReset_LoadedRunningPlugin() {
	conf, err := s.db.GetPluginConfByUserAndPath(1, mock.ModulePath)
	s.Require().NoError(err)
	s.Require().NotNil(conf)

	// Put sensitive config/storage and history on the running plugin.
	conf.Config = []byte("testkey: LOADED-SECRET\n")
	conf.Storage = []byte("loaded-storage-secret")
	s.Require().NoError(s.db.UpdatePluginConf(conf))
	s.Require().NoError(s.db.CreateMessage(&model.Message{
		ID: 4001, ApplicationID: conf.ApplicationID, Title: "plugin history", Message: "old",
	}))
	s.Require().NoError(s.db.CreateMessage(&model.Message{ID: 4002, ApplicationID: 2, Title: "other", Message: "keep"}))
	s.Require().NoError(s.db.CreateApplication(&model.Application{
		ID: 300, UserID: 1, Token: "manual-app-token", Name: "Manual", Internal: false,
	}))
	s.Require().NoError(s.db.CreateMessage(&model.Message{ID: 4003, ApplicationID: 300, Title: "manual", Message: "keep"}))

	// Enable the plugin through the manager so it is genuinely running.
	s.Require().NoError(s.manager.SetPluginEnabled(conf.ID, true))
	inst, err := s.manager.Instance(conf.ID)
	s.Require().NoError(err)
	runningMock := inst.(*mock.PluginInstance)
	s.Assert().True(runningMock.Enabled)
	oldToken := conf.Token

	// Preview reports the live running instance.
	code, preview := s.callPreview(1, mock.ModulePath)
	s.Assert().Equal(200, code)
	s.Assert().True(preview.Loaded)
	s.Require().Len(preview.Targets, 1, "owner scope must only list user 1's mock conf")
	target := preview.Targets[0]
	s.Assert().Equal(conf.ID, target.PluginConfID)
	s.Assert().True(target.InstanceLoaded)
	s.Assert().True(target.Running)
	s.Require().NotNil(target.Application)
	s.Assert().Equal(conf.ApplicationID, target.Application.ID)
	s.Assert().Equal(int64(1), target.Application.MessageCount)

	// Confirm reset.
	confirmTrue := true
	code, result, body := s.callReset(1, mock.ModulePath, &confirmTrue)
	s.Assert().Equal(200, code, string(body))
	s.Assert().Equal(1, result.DeletedConfs)
	s.Assert().Equal(1, result.DeletedApplications)
	s.Assert().Equal(int64(1), result.DeletedMessages)
	s.Assert().Equal(1, result.StoppedInstances)
	s.Assert().True(result.Verified)
	s.Require().Len(result.Targets, 1)
	s.Assert().True(result.Targets[0].InstanceStopped)

	// Database rows are gone together (no config-deleted/app-alive state).
	s.assertLegacyGone(conf.ID, conf.ApplicationID, 4001)
	tokenConf, err := s.db.GetPluginConfByToken(oldToken)
	s.Require().NoError(err)
	s.Assert().Nil(tokenConf)

	// The running instance was safely disabled and detached from the manager.
	s.Assert().False(runningMock.Enabled, "running plugin must have been disabled")
	_, err = s.manager.Instance(conf.ID)
	s.Assert().Error(err, "detached instance must no longer be resolvable")
	s.Assert().False(s.manager.HasInstance(conf.ID))

	// The other user's same-plugin configuration/instance is untouched and
	// its message pipeline still works.
	conf2, err := s.db.GetPluginConfByUserAndPath(2, mock.ModulePath)
	s.Require().NoError(err)
	s.Require().NotNil(conf2)
	inst2, err := s.manager.Instance(conf2.ID)
	s.Require().NoError(err)
	otherMock := inst2.(*mock.PluginInstance)
	s.Assert().True(s.manager.HasInstance(conf2.ID))
	app2, err := s.db.GetApplicationByID(2)
	s.Require().NoError(err)
	s.Assert().NotNil(app2)

	otherMock.TriggerMessage()
	assert.Eventually(s.T(), func() bool {
		count, err := s.db.CountMessagesByApplication(2)
		return err == nil && count >= 2
	}, 2*time.Second, 10*time.Millisecond, "other plugin must still deliver messages after reset")

	// Unrelated manual app/message survive.
	manualApp, err := s.db.GetApplicationByID(300)
	s.Require().NoError(err)
	s.Assert().NotNil(manualApp)
	msg4003, err := s.db.GetMessageByID(4003)
	s.Require().NoError(err)
	s.Assert().NotNil(msg4003)
}

// replacePlugin is a stand-in for a same-name reinstalled plugin. It reports
// the exact same module path as the removed legacy plugin but ships a fresh
// default configuration.
type replacePlugin struct{}

func (p *replacePlugin) PluginInfo() compat.Info {
	return compat.Info{ModulePath: resetReplacePath, Name: "Same Name Replacement"}
}

func (p *replacePlugin) NewPluginInstance(ctx compat.UserContext) compat.PluginInstance {
	return &replaceInstance{config: &replaceConfig{APIKey: "new-default-key"}}
}

func (p *replacePlugin) APIVersion() string { return "v1" }

type replaceConfig struct {
	APIKey string `yaml:"api_key"`
}

type replaceInstance struct {
	config         *replaceConfig
	enabled        bool
	storageHandler compat.StorageHandler
}

func (i *replaceInstance) Enable() error                { i.enabled = true; return nil }
func (i *replaceInstance) Disable() error               { i.enabled = false; return nil }
func (i *replaceInstance) GetDisplay(_ *url.URL) string { return "" }
func (i *replaceInstance) DefaultConfig() any {
	return &replaceConfig{APIKey: "new-default-key"}
}

func (i *replaceInstance) ValidateAndSetConfig(c any) error {
	i.config = c.(*replaceConfig)
	return nil
}
func (i *replaceInstance) SetMessageHandler(compat.MessageHandler)   {}
func (i *replaceInstance) RegisterWebhook(string, *gin.RouterGroup)  {}
func (i *replaceInstance) SetStorageHandler(h compat.StorageHandler) { i.storageHandler = h }
func (i *replaceInstance) Supports() compat.Capabilities {
	return compat.Capabilities{compat.Configurer, compat.Storager, compat.Messenger}
}
func (i *replaceInstance) SetStorage(b []byte) error { return i.storageHandler.Save(b) }
func (i *replaceInstance) GetStorage() ([]byte, error) {
	return i.storageHandler.Load()
}

// TestReset_SameNameReplacement verifies that after resetting the legacy data,
// a reinstalled plugin with the same module path gets a brand new config,
// token, storage and internal application and can never read the old secrets.
func (s *PluginResetSuite) TestReset_SameNameReplacement() {
	oldSecret := "OLD-SENSITIVE-KEY-MUST-NOT-BE-REUSED"
	s.seedLegacyPlugin(1, resetReplacePath, 1101, 2101, []uint{3101, 3102},
		[]byte("api_key: "+oldSecret+"\n"), []byte("old-sensitive-storage"))

	// The reset API runs against the manager that does NOT have the
	// replacement plugin loaded yet (the file was moved away).
	code, preview := s.callPreview(1, resetReplacePath)
	s.Assert().Equal(200, code)
	s.Assert().False(preview.Loaded)

	confirmTrue := true
	code, result, body := s.callReset(1, resetReplacePath, &confirmTrue)
	s.Assert().Equal(200, code, string(body))
	s.Assert().Equal(1, result.DeletedConfs)
	s.Assert().Equal(1, result.DeletedApplications)
	s.Assert().Equal(int64(2), result.DeletedMessages)
	s.Assert().True(result.Verified)
	s.assertLegacyGone(1101, 2101, 3101, 3102)

	// Old capability tokens are dead.
	oldConf, err := s.db.GetPluginConfByToken("legacy-plugin-1101")
	s.Require().NoError(err)
	s.Assert().Nil(oldConf)
	oldApp, err := s.db.GetApplicationByToken("legacy-app-2101")
	s.Require().NoError(err)
	s.Assert().Nil(oldApp)

	// Simulate reinstall + restart: a fresh manager loads the same module path
	// (new implementation) and initializes the user.
	replacementManager, err := plugin.NewManager(s.db, "", nil, s)
	s.Require().NoError(err)
	s.Require().NoError(replacementManager.LoadPlugin(&replacePlugin{}))
	s.Require().NoError(replacementManager.InitializeForUserID(1))
	s.a.Manager = replacementManager

	newConf, err := s.db.GetPluginConfByUserAndPath(1, resetReplacePath)
	s.Require().NoError(err)
	s.Require().NotNil(newConf, "reinstall must create a fresh configuration")
	s.Assert().NotEqual(uint(1101), newConf.ID, "new configuration must have a new id")
	s.Assert().NotEqual("legacy-plugin-1101", newConf.Token, "new plugin token must differ")
	s.Assert().Empty(newConf.Storage, "new plugin storage must start empty")
	s.Assert().NotContains(string(newConf.Config), oldSecret, "new config must not contain old secret")

	newConfig := new(replaceConfig)
	s.Require().NoError(yaml.Unmarshal(newConf.Config, newConfig))
	s.Assert().Equal("new-default-key", newConfig.APIKey, "new plugin must use its own default config")

	newApp, err := s.db.GetApplicationByID(newConf.ApplicationID)
	s.Require().NoError(err)
	s.Require().NotNil(newApp)
	s.Assert().True(newApp.Internal)
	s.Assert().NotEqual(uint(2101), newApp.ID, "reinstall must create a new internal application")
	s.Assert().NotEqual("legacy-app-2101", newApp.Token)

	// The new instance's storage handler is backed by the NEW empty storage,
	// never the old blob.
	inst, err := replacementManager.Instance(newConf.ID)
	s.Require().NoError(err)
	replacementInst := inst.(*replaceInstance)
	stored, err := replacementInst.GetStorage()
	s.Require().NoError(err)
	s.Assert().Empty(stored)
	s.Require().NoError(replacementInst.SetStorage([]byte("new-storage-value")))
	reloaded, err := s.db.GetPluginConfByID(newConf.ID)
	s.Require().NoError(err)
	s.Assert().Equal([]byte("new-storage-value"), reloaded.Storage)
	s.Assert().NotContains(string(reloaded.Storage), "old-sensitive-storage")

	// Preview through the replacement manager now reports the plugin loaded and
	// the report contains no old secret.
	code, preview = s.callPreview(1, resetReplacePath)
	s.Assert().Equal(200, code)
	s.Assert().True(preview.Loaded)
	s.Require().Len(preview.Targets, 1)
	s.Assert().Equal(newConf.ID, preview.Targets[0].PluginConfID)
	previewRaw, _ := json.Marshal(preview)
	s.Assert().NotContains(string(previewRaw), oldSecret)
}

// faultyResetDB injects a failure into the atomic reset database call.
type faultyResetDB struct {
	*testdb.Database
	failReset bool
}

func (f *faultyResetDB) ResetPluginData(modulePath string, userID uint, scopeToUser bool) (*model.PluginResetReport, error) {
	if f.failReset {
		return nil, errors.New("injected database failure")
	}
	return f.Database.ResetPluginData(modulePath, userID, scopeToUser)
}

// TestReset_DatabaseFailureInjection verifies that a database failure leaves
// all rows in place (transaction rollback at the database layer is covered in
// database/plugin_reset_test.go), restores the stopped runtime instance, and
// that a retry after the fault clears succeeds.
func (s *PluginResetSuite) TestReset_DatabaseFailureInjection() {
	conf, err := s.db.GetPluginConfByUserAndPath(1, mock.ModulePath)
	s.Require().NoError(err)
	s.Require().NotNil(conf)
	conf.Config = []byte("testkey: SECRET-ON-FAILURE\n")
	conf.Storage = []byte("storage-on-failure")
	s.Require().NoError(s.db.UpdatePluginConf(conf))
	s.Require().NoError(s.db.CreateMessage(&model.Message{
		ID: 4001, ApplicationID: conf.ApplicationID, Title: "history", Message: "must survive",
	}))
	s.Require().NoError(s.manager.SetPluginEnabled(conf.ID, true))
	inst, err := s.manager.Instance(conf.ID)
	s.Require().NoError(err)
	runningMock := inst.(*mock.PluginInstance)
	s.Assert().True(runningMock.Enabled)
	oldToken := conf.Token

	faulty := &faultyResetDB{Database: s.db, failReset: true}
	s.a.DB = faulty

	// Preview still works through the read path.
	code, preview := s.callPreview(1, mock.ModulePath)
	s.Assert().Equal(200, code)
	s.Require().Len(preview.Targets, 1)
	s.Assert().True(preview.Targets[0].Running)

	// The confirmed reset hits the injected database failure. Direct handler
	// calls do not run the gerror response middleware, so only the status
	// code is asserted here; the error JSON body is covered by router tests.
	confirmTrue := true
	code, _, _ = s.callReset(1, mock.ModulePath, &confirmTrue)
	s.Assert().Equal(500, code)

	// No partial deletion: config, app and messages all remain with contents.
	remainingConf, err := s.db.GetPluginConfByID(conf.ID)
	s.Require().NoError(err)
	s.Require().NotNil(remainingConf, "failed reset must not delete the plugin conf")
	s.Assert().Equal([]byte("testkey: SECRET-ON-FAILURE\n"), remainingConf.Config)
	s.Assert().Equal([]byte("storage-on-failure"), remainingConf.Storage)
	app, err := s.db.GetApplicationByID(conf.ApplicationID)
	s.Require().NoError(err)
	s.Assert().NotNil(app, "failed reset must not delete the application")
	msg, err := s.db.GetMessageByID(4001)
	s.Require().NoError(err)
	s.Assert().NotNil(msg, "failed reset must not delete messages")
	tokenConf, err := s.db.GetPluginConfByToken(oldToken)
	s.Require().NoError(err)
	s.Assert().NotNil(tokenConf)

	// The stopped instance was restored to running state and stays registered.
	s.Assert().True(runningMock.Enabled, "runtime instance must be restored after transaction failure")
	s.Assert().True(s.manager.HasInstance(conf.ID))

	// Clear the fault and retry: the reset now commits cleanly.
	faulty.failReset = false
	code, result, body := s.callReset(1, mock.ModulePath, &confirmTrue)
	s.Assert().Equal(200, code, string(body))
	s.Assert().True(result.Verified)
	s.Assert().Equal(1, result.DeletedConfs)
	s.assertLegacyGone(conf.ID, conf.ApplicationID, 4001)
	s.Assert().False(runningMock.Enabled)
	s.Assert().False(s.manager.HasInstance(conf.ID))
}

// TestReset_InvalidInput covers request validation edge cases.
func (s *PluginResetSuite) TestReset_InvalidInput() {
	// Missing module path.
	recorder := httptestRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptestNewRequest("POST", "/plugin/reset", bytes.NewReader([]byte(`{"confirm":true}`)))
	ctx.Request.Header.Set("Content-Type", "application/json")
	test.WithUser(ctx, 1)
	s.a.Reset(ctx)
	s.Assert().Equal(400, recorder.Code)

	// Malformed JSON.
	recorder = httptestRecorder()
	ctx, _ = gin.CreateTestContext(recorder)
	ctx.Request = httptestNewRequest("POST", "/plugin/reset", bytes.NewReader([]byte(`{not json`)))
	ctx.Request.Header.Set("Content-Type", "application/json")
	test.WithUser(ctx, 1)
	s.a.Reset(ctx)
	s.Assert().Equal(400, recorder.Code)

	// Empty module path via preview.
	recorder = httptestRecorder()
	ctx, _ = gin.CreateTestContext(recorder)
	ctx.Request = httptestNewRequest("GET", "/plugin/reset/preview?modulePath=", nil)
	test.WithUser(ctx, 1)
	s.a.ResetPreview(ctx)
	s.Assert().Equal(400, recorder.Code)
}
