package model

// PluginResetTargetResult is the per-configuration outcome of a plugin reset
// transaction. It describes what was deleted for a single plugin_conf row.
type PluginResetTargetResult struct {
	// PluginConfID is the id of the deleted plugin configuration.
	PluginConfID uint `json:"pluginConfId"`
	// UserID is the owner of the plugin configuration.
	UserID uint `json:"userId"`
	// ApplicationID is the internal application linked to the plugin configuration,
	// or 0 when the plugin has no Messenger capability.
	ApplicationID uint `json:"applicationId"`
	// ApplicationDeleted reports whether the linked internal application was
	// deleted as part of the transaction.
	ApplicationDeleted bool `json:"applicationDeleted"`
	// DeletedMessages is the number of historical messages deleted together
	// with the linked internal application.
	DeletedMessages int64 `json:"deletedMessages"`
}

// PluginResetReport is the atomic result of resetting all plugin
// configurations that match a module path within the authorized scope.
type PluginResetReport struct {
	// ModulePath is the plugin module path that was reset.
	ModulePath string `json:"modulePath"`
	// Targets contains the per-configuration deletion outcomes.
	Targets []PluginResetTargetResult `json:"targets"`
	// DeletedConfs is the number of plugin_conf rows deleted.
	DeletedConfs int `json:"deletedConfs"`
	// DeletedApplications is the number of internal applications deleted.
	DeletedApplications int `json:"deletedApplications"`
	// DeletedMessages is the total number of messages deleted from the
	// affected internal applications.
	DeletedMessages int64 `json:"deletedMessages"`
}
