package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
	"github.com/rs/zerolog/log"
)

// PluginResetPreview is the impact report shown before a plugin configuration
// is reset. It never contains configuration values, storage bytes or tokens,
// only sizes and references so an administrator can verify what will be
// removed.
//
// swagger:model PluginResetPreview
type PluginResetPreview struct {
	// The stable plugin identity: the module path reported by the plugin.
	//
	// required: true
	// example: github.com/gotify/server/v3/plugin/example/echo
	ModulePath string `json:"modulePath"`
	// The human readable plugin name from the loaded plugin info, or the
	// module path when no plugin with this path is currently loaded.
	//
	// example: Echo plugin
	PluginName string `json:"pluginName"`
	// Loaded reports whether a plugin binary with this module path is loaded
	// in the running process. False means the plugin file is missing even
	// though database configurations still exist.
	//
	// required: true
	Loaded bool `json:"loaded"`
	// Scope of the returned targets for the authenticated identity:
	// "owner" for a regular user (only their own configurations), or
	// "admin" for an administrator (all configurations for the module path).
	//
	// required: true
	// example: admin
	Scope string `json:"scope"`
	// The id of the authenticated user performing the preview.
	//
	// required: true
	// example: 1
	CallerUserID uint `json:"callerUserId"`
	// Number of affected plugin configurations.
	//
	// required: true
	// example: 2
	TotalConfs int `json:"totalConfs"`
	// Number of linked internal applications that will be removed.
	//
	// required: true
	// example: 2
	TotalApplications int `json:"totalApplications"`
	// Number of historical messages stored in the linked internal
	// applications that will be removed.
	//
	// required: true
	// example: 17
	TotalMessages int64 `json:"totalMessages"`
	// Total size in bytes of the YAML configurations that will be removed.
	TotalConfigBytes int `json:"totalConfigBytes"`
	// Total size in bytes of the plugin storage blobs that will be removed.
	TotalStorageBytes int `json:"totalStorageBytes"`
	// The affected configurations with their linked applications.
	//
	// required: true
	Targets []PluginResetTarget `json:"targets"`
	// The deterministic cleanup rules applied by the confirmed reset.
	//
	// required: true
	Rules PluginResetRules `json:"rules"`
}

// PluginResetTarget describes one affected plugin configuration.
//
// swagger:model PluginResetTarget
type PluginResetTarget struct {
	// The plugin configuration id.
	//
	// required: true
	// example: 7
	PluginConfID uint `json:"pluginConfId"`
	// The owner user id of the configuration.
	//
	// required: true
	// example: 1
	UserID uint `json:"userId"`
	// The owner user name. Only populated for administrators resetting
	// configurations of other users.
	//
	// example: admin
	UserName string `json:"userName,omitempty"`
	// The plugin module path.
	//
	// required: true
	ModulePath string `json:"modulePath"`
	// The persisted enabled flag of the configuration.
	//
	// required: true
	Enabled bool `json:"enabled"`
	// Whether a live plugin instance exists for this configuration in the
	// running manager (false for a configuration whose plugin file is gone).
	//
	// required: true
	InstanceLoaded bool `json:"instanceLoaded"`
	// Whether the instance is currently running (enabled and loaded).
	//
	// required: true
	Running bool `json:"running"`
	// Whether a non-empty YAML configuration is stored.
	HasConfig bool `json:"hasConfig"`
	// Size of the stored YAML configuration in bytes. The content is never
	// returned by the preview.
	ConfigBytes int `json:"configBytes"`
	// Whether a non-empty plugin storage blob is stored.
	HasStorage bool `json:"hasStorage"`
	// Size of the stored plugin storage in bytes. The content is never
	// returned by the preview.
	StorageBytes int `json:"storageBytes"`
	// The auto generated internal application linked to this plugin, when the
	// plugin provides the Messenger capability and the application still exists.
	Application *PluginResetApplication `json:"application,omitempty"`
}

// PluginResetApplication describes the internal application affected by a
// plugin reset. Tokens are never exposed.
//
// swagger:model PluginResetApplication
type PluginResetApplication struct {
	// The application id.
	//
	// required: true
	// example: 12
	ID uint `json:"id"`
	// The application name.
	//
	// required: true
	// example: Echo plugin
	Name string `json:"name"`
	// Always true for the auto generated plugin application.
	//
	// required: true
	Internal bool `json:"internal"`
	// Number of historical messages of this application that will be deleted.
	//
	// required: true
	MessageCount int64 `json:"messageCount"`
	// The stored image file name, when a custom image was uploaded.
	Image string `json:"image,omitempty"`
}

// PluginResetRules documents the exact, verifiable cleanup semantics.
//
// swagger:model PluginResetRules
type PluginResetRules struct {
	// The plugin_conf row (including its YAML config and webhook token) is deleted.
	DeletePluginConfig bool `json:"deletePluginConfig"`
	// The plugin storage blob (plugin_conf.storage) is deleted with the row.
	DeletePluginStorage bool `json:"deletePluginStorage"`
	// The auto generated internal application linked to the plugin is deleted.
	DeleteInternalApplication bool `json:"deleteInternalApplication"`
	// All historical messages of the deleted internal application are deleted
	// in the same transaction.
	DeleteApplicationMessages bool `json:"deleteApplicationMessages"`
	// Configurations, instances and data of every other plugin module path are
	// left untouched.
	OtherPluginsUntouched bool `json:"otherPluginsUntouched"`
	// Applications not linked to the reset plugin (user created apps and other
	// plugins' internal apps) are left untouched.
	OtherApplicationsUntouched bool `json:"otherApplicationsUntouched"`
	// Messages of applications not linked to the reset plugin are left untouched.
	OtherMessagesUntouched bool `json:"otherMessagesUntouched"`
	// A later reinstall of a plugin with the same module path creates a fresh
	// configuration, token, storage and internal application and can never
	// read the old configuration or secrets.
	FreshReinstall bool `json:"freshReinstall"`
}

// PluginResetRequest is the explicit confirmation body for a plugin reset.
//
// swagger:model PluginResetRequest
type PluginResetRequest struct {
	// The plugin module path to reset. Must equal the path shown in the preview.
	//
	// required: true
	// example: github.com/gotify/server/v3/plugin/example/echo
	ModulePath string `json:"modulePath"`
	// Must be true to perform the reset. The preview is not persisted and is
	// re-evaluated under the same authenticated identity at submit time.
	//
	// required: true
	// example: true
	Confirm bool `json:"confirm"`
}

// PluginResetResult is returned after a confirmed reset has committed.
//
// swagger:model PluginResetResult
type PluginResetResult struct {
	// The plugin module path that was reset.
	//
	// required: true
	ModulePath string `json:"modulePath"`
	// Scope of the cleanup ("owner" or "admin").
	//
	// required: true
	Scope string `json:"scope"`
	// Number of plugin configurations deleted.
	//
	// required: true
	DeletedConfs int `json:"deletedConfs"`
	// Number of internal applications deleted.
	//
	// required: true
	DeletedApplications int `json:"deletedApplications"`
	// Number of historical messages deleted.
	//
	// required: true
	DeletedMessages int64 `json:"deletedMessages"`
	// Number of live plugin instances that were safely disabled before the
	// database transaction.
	//
	// required: true
	StoppedInstances int `json:"stoppedInstances"`
	// Per-configuration deletion outcomes.
	Targets []PluginResetTargetResult `json:"targets"`
	// Verified reports whether a follow-up read found no remaining
	// configurations for the module path within the authorized scope.
	//
	// required: true
	Verified bool `json:"verified"`
}

// PluginResetTargetResult is the per-configuration outcome of a reset.
//
// swagger:model PluginResetTargetResult
type PluginResetTargetResult struct {
	// The deleted plugin configuration id.
	//
	// required: true
	PluginConfID uint `json:"pluginConfId"`
	// The owner user id.
	//
	// required: true
	UserID uint `json:"userId"`
	// The linked internal application id (0 when none).
	//
	// required: true
	ApplicationID uint `json:"applicationId"`
	// Whether the linked internal application was deleted.
	//
	// required: true
	ApplicationDeleted bool `json:"applicationDeleted"`
	// Number of messages deleted with the application.
	//
	// required: true
	DeletedMessages int64 `json:"deletedMessages"`
	// Whether a live instance for this configuration was stopped.
	//
	// required: true
	InstanceStopped bool `json:"instanceStopped"`
}

func defaultPluginResetRules() PluginResetRules {
	return PluginResetRules{
		DeletePluginConfig:         true,
		DeletePluginStorage:        true,
		DeleteInternalApplication:  true,
		DeleteApplicationMessages:  true,
		OtherPluginsUntouched:      true,
		OtherApplicationsUntouched: true,
		OtherMessagesUntouched:     true,
		FreshReinstall:             true,
	}
}

// ResetPreview returns the impact of resetting a plugin configuration.
//
// It reports whether a plugin with the given module path is currently loaded
// and lists every configuration and linked internal application the caller is
// allowed to reset (the caller's own configurations for a regular user, all
// configurations for an administrator). It does not modify any data and never
// returns configuration secrets or tokens.
//
// swagger:operation GET /plugin/reset/preview plugin getPluginResetPreview
//
// Preview the data affected by a plugin configuration reset.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	parameters:
//	- name: modulePath
//	  in: query
//	  description: the plugin module path to inspect
//	  required: true
//	  type: string
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      $ref: "#/definitions/PluginResetPreview"
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: No plugin configuration found for the module path in the caller's scope
//	    schema:
//	        $ref: "#/definitions/Error"
//	  500:
//	    description: Internal Server Error
//	    schema:
//	        $ref: "#/definitions/Error"
func (c *PluginAPI) ResetPreview(ctx *gin.Context) {
	modulePath := strings.TrimSpace(ctx.Query("modulePath"))
	if modulePath == "" {
		ctx.AbortWithError(400, errors.New("query parameter modulePath is required"))
		return
	}
	if !validPluginModulePath(modulePath) {
		ctx.AbortWithError(400, errors.New("invalid modulePath"))
		return
	}

	caller, ok := c.requireResetCaller(ctx)
	if !ok {
		return
	}

	confs, err := c.fetchResetConfs(caller, modulePath)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	if len(confs) == 0 {
		ctx.AbortWithError(404, fmt.Errorf("no plugin configuration found for module path %q", modulePath))
		return
	}

	targets, err := c.buildResetTargets(confs)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}

	ctx.JSON(200, c.newResetPreview(caller, modulePath, targets))
}

// Reset performs the confirmed plugin configuration reset.
//
// The request must explicitly contain "confirm": true. Authorization and the
// affected set are re-evaluated under the same authenticated identity at
// submit time; the preview response is not trusted or persisted. Live
// instances of affected plugins are safely disabled first, then all
// configuration rows, linked internal applications and their historical
// messages are deleted in a single database transaction. If the transaction
// fails it is rolled back and the stopped instances are restored, so no
// partial "config deleted but application still alive" state is possible.
//
// swagger:operation POST /plugin/reset plugin resetPlugin
//
// Reset plugin configurations and their linked applications.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	parameters:
//	- name: body
//	  in: body
//	  description: the reset confirmation
//	  required: true
//	  schema:
//	    $ref: "#/definitions/PluginResetRequest"
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      $ref: "#/definitions/PluginResetResult"
//	  400:
//	    description: Bad Request (missing modulePath or explicit confirmation)
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: No plugin configuration found for the module path in the caller's scope
//	    schema:
//	        $ref: "#/definitions/Error"
//	  500:
//	    description: Internal Server Error (the transaction was rolled back and no data was deleted)
//	    schema:
//	        $ref: "#/definitions/Error"
func (c *PluginAPI) Reset(ctx *gin.Context) {
	request, err := decodePluginResetRequest(ctx)
	if err != nil {
		ctx.AbortWithError(400, fmt.Errorf("invalid request body: %w", err))
		return
	}
	modulePath := strings.TrimSpace(request.ModulePath)
	if modulePath == "" {
		ctx.AbortWithError(400, errors.New("modulePath is required"))
		return
	}
	if !validPluginModulePath(modulePath) {
		ctx.AbortWithError(400, errors.New("invalid modulePath"))
		return
	}
	if !request.Confirm {
		ctx.AbortWithError(400, errors.New("reset requires explicit confirmation: first review GET /plugin/reset/preview and send \"confirm\": true"))
		return
	}

	caller, ok := c.requireResetCaller(ctx)
	if !ok {
		return
	}

	// Re-evaluate the affected set under the same identity instead of trusting
	// the earlier preview.
	confs, err := c.fetchResetConfs(caller, modulePath)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	if len(confs) == 0 {
		ctx.AbortWithError(404, fmt.Errorf("no plugin configuration found for module path %q", modulePath))
		return
	}

	targets, err := c.buildResetTargets(confs)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}

	confIDs := make([]uint, 0, len(confs))
	for _, conf := range confs {
		confIDs = append(confIDs, conf.ID)
	}

	// Step 1: safely stop every live affected plugin instance before any
	// database mutation. A plugin that cannot be disabled aborts the reset
	// with all data intact.
	stopped, stopErr := c.Manager.StopInstancesForReset(confIDs)
	if stopErr != nil {
		if restoreErr := c.Manager.RestoreInstances(stopped); restoreErr != nil {
			log.Error().Err(restoreErr).Msg("Failed to re-enable plugin instances after reset abort")
		}
		ctx.AbortWithError(500, fmt.Errorf("failed to safely stop running plugin: %w", stopErr))
		return
	}
	stoppedSet := make(map[uint]bool, len(stopped))
	for _, id := range stopped {
		stoppedSet[id] = true
	}

	// Step 2: atomic database cleanup. The transaction deletes messages, the
	// internal applications and the configuration rows together; on error
	// gorm rolls everything back.
	scopeToUser := !caller.Admin
	scopeUserID := uint(0)
	if scopeToUser {
		scopeUserID = caller.ID
	}
	report, dbErr := c.DB.ResetPluginData(modulePath, scopeUserID, scopeToUser)
	if dbErr != nil {
		// The transaction was rolled back; restore the runtime so stopped
		// instances match the untouched database state.
		if restoreErr := c.Manager.RestoreInstances(stopped); restoreErr != nil {
			log.Error().Err(restoreErr).Msg("Failed to restore plugin instances after reset transaction failure")
		}
		ctx.AbortWithError(500, fmt.Errorf("plugin reset failed; the database transaction was rolled back and no configuration or application was deleted: %w", dbErr))
		return
	}

	// Step 3: remove the detached instances from the manager. Old plugin code
	// is no longer reachable by configuration id and its webhook routes are
	// rejected because the configuration row no longer exists.
	c.Manager.DetachInstances(confIDs)

	// Step 4: remove customized images of the deleted internal applications
	// best-effort. File deletion is not part of the database transaction,
	// mirroring the existing application deletion behavior.
	c.removeResetImages(targets)

	// Step 5: verify the authorized scope is now empty.
	remaining, verifyErr := c.fetchResetConfs(caller, modulePath)
	verified := verifyErr == nil && len(remaining) == 0
	if verifyErr != nil {
		log.Error().Err(verifyErr).Str("module_path", modulePath).Msg("Post-reset verification query failed")
	}

	result := &PluginResetResult{
		ModulePath:          modulePath,
		Scope:               resetScope(caller),
		DeletedConfs:        report.DeletedConfs,
		DeletedApplications: report.DeletedApplications,
		DeletedMessages:     report.DeletedMessages,
		StoppedInstances:    len(stopped),
		Targets:             make([]PluginResetTargetResult, 0, len(report.Targets)),
		Verified:            verified,
	}
	for _, target := range report.Targets {
		result.Targets = append(result.Targets, PluginResetTargetResult{
			PluginConfID:       target.PluginConfID,
			UserID:             target.UserID,
			ApplicationID:      target.ApplicationID,
			ApplicationDeleted: target.ApplicationDeleted,
			DeletedMessages:    target.DeletedMessages,
			InstanceStopped:    stoppedSet[target.PluginConfID],
		})
	}

	log.Info().
		Str("module_path", modulePath).
		Uint("caller_user_id", caller.ID).
		Bool("caller_admin", caller.Admin).
		Int("deleted_confs", result.DeletedConfs).
		Int("deleted_applications", result.DeletedApplications).
		Int64("deleted_messages", result.DeletedMessages).
		Int("stopped_instances", result.StoppedInstances).
		Bool("verified", verified).
		Msg("Plugin configuration reset")

	ctx.JSON(200, result)
}

func (c *PluginAPI) requireResetCaller(ctx *gin.Context) (*model.User, bool) {
	userID := auth.GetUserID(ctx)
	user, err := c.DB.GetUserByID(userID)
	if err != nil {
		ctx.AbortWithError(500, err)
		return nil, false
	}
	if user == nil {
		ctx.AbortWithError(401, errors.New("authenticated user no longer exists"))
		return nil, false
	}
	return user, true
}

// fetchResetConfs returns the configurations for modulePath scoped to the
// caller: regular users only get their own rows, administrators get all rows.
func (c *PluginAPI) fetchResetConfs(caller *model.User, modulePath string) ([]*model.PluginConf, error) {
	confs, err := c.DB.GetPluginConfsByModulePath(modulePath)
	if err != nil {
		return nil, err
	}
	if caller.Admin {
		return confs, nil
	}
	scoped := make([]*model.PluginConf, 0, len(confs))
	for _, conf := range confs {
		if conf.UserID == caller.ID {
			scoped = append(scoped, conf)
		}
	}
	return scoped, nil
}

func (c *PluginAPI) buildResetTargets(confs []*model.PluginConf) ([]PluginResetTarget, error) {
	userNames := make(map[uint]string)
	targets := make([]PluginResetTarget, 0, len(confs))

	for _, conf := range confs {
		target := PluginResetTarget{
			PluginConfID: conf.ID,
			UserID:       conf.UserID,
			ModulePath:   conf.ModulePath,
			Enabled:      conf.Enabled,
			HasConfig:    len(conf.Config) > 0,
			ConfigBytes:  len(conf.Config),
			HasStorage:   len(conf.Storage) > 0,
			StorageBytes: len(conf.Storage),
		}

		if name, ok := userNames[conf.UserID]; ok {
			target.UserName = name
		} else if user, err := c.DB.GetUserByID(conf.UserID); err != nil {
			return nil, err
		} else if user != nil {
			userNames[conf.UserID] = user.Name
			target.UserName = user.Name
		}

		if instance, err := c.Manager.Instance(conf.ID); err == nil && instance != nil {
			target.InstanceLoaded = true
			// The persisted enabled flag is updated after every successful
			// enable/disable and after failed auto-enable at startup, so it
			// reflects the running state of a loaded instance.
			target.Running = conf.Enabled
		}

		if conf.ApplicationID != 0 {
			app, err := c.DB.GetApplicationByID(conf.ApplicationID)
			if err != nil {
				return nil, err
			}
			if app != nil && app.UserID == conf.UserID {
				messageCount, err := c.DB.CountMessagesByApplication(app.ID)
				if err != nil {
					return nil, err
				}
				target.Application = &PluginResetApplication{
					ID:           app.ID,
					Name:         app.Name,
					Internal:     app.Internal,
					MessageCount: messageCount,
					Image:        app.Image,
				}
			}
		}

		targets = append(targets, target)
	}
	return targets, nil
}

func (c *PluginAPI) newResetPreview(caller *model.User, modulePath string, targets []PluginResetTarget) *PluginResetPreview {
	preview := &PluginResetPreview{
		ModulePath:   modulePath,
		PluginName:   modulePath,
		Loaded:       c.Manager.PluginLoaded(modulePath),
		Scope:        resetScope(caller),
		CallerUserID: caller.ID,
		TotalConfs:   len(targets),
		Targets:      targets,
		Rules:        defaultPluginResetRules(),
	}
	if preview.Loaded {
		info := c.Manager.PluginInfo(modulePath)
		if name := info.String(); name != "" && name != "UNKNOWN" {
			preview.PluginName = name
		}
	}
	for _, target := range targets {
		if target.Application != nil {
			preview.TotalApplications++
			preview.TotalMessages += target.Application.MessageCount
		}
		preview.TotalConfigBytes += target.ConfigBytes
		preview.TotalStorageBytes += target.StorageBytes
	}
	return preview
}

func (c *PluginAPI) removeResetImages(targets []PluginResetTarget) {
	if c.ImageDir == "" {
		return
	}
	for _, target := range targets {
		if target.Application == nil || target.Application.Image == "" {
			continue
		}
		imagePath := filepath.Join(c.ImageDir, filepath.Base(target.Application.Image))
		if err := os.Remove(imagePath); err != nil && !os.IsNotExist(err) {
			log.Warn().Err(err).Str("image", imagePath).Msg("Failed to remove image of reset plugin application")
		}
	}
}

func resetScope(caller *model.User) string {
	if caller.Admin {
		return "admin"
	}
	return "owner"
}

func decodePluginResetRequest(ctx *gin.Context) (PluginResetRequest, error) {
	request := PluginResetRequest{}
	raw, err := io.ReadAll(ctx.Request.Body)
	if err != nil {
		return request, err
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return request, err
		}
	}
	if request.ModulePath == "" {
		request.ModulePath = ctx.Query("modulePath")
	}
	if !request.Confirm {
		switch strings.ToLower(strings.TrimSpace(ctx.Query("confirm"))) {
		case "true", "1", "yes":
			request.Confirm = true
		}
	}
	return request, nil
}

// validPluginModulePath performs conservative validation of the module path
// identifier. The value is always used as a parameterized SQL argument, so
// the main goal is rejecting empty, oversized or control-character input.
func validPluginModulePath(modulePath string) bool {
	if modulePath == "" || len(modulePath) > 512 {
		return false
	}
	for _, r := range modulePath {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}
