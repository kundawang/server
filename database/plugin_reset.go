package database

import (
	"fmt"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetPluginConfsByModulePath returns all plugin configurations that belong to
// the given plugin module path, across all users. The caller is responsible
// for scoping the result to the authenticated owner or to an administrator.
func (d *GormDatabase) GetPluginConfsByModulePath(modulePath string) ([]*model.PluginConf, error) {
	var confs []*model.PluginConf
	err := d.DB.Where("module_path = ?", modulePath).Order("id ASC").Find(&confs).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return confs, err
}

// CountMessagesByApplication returns the number of messages stored for the
// given application.
func (d *GormDatabase) CountMessagesByApplication(applicationID uint) (int64, error) {
	var count int64
	err := d.DB.Model(&model.Message{}).Where("application_id = ?", applicationID).Count(&count).Error
	return count, err
}

// ResetPluginData atomically removes every plugin configuration matching
// modulePath within the authorized scope (all users when scopeToUser is false
// for an administrator, only userID's configurations when scopeToUser is
// true for an owner).
//
// For each configuration it deletes, in the same transaction:
//   - all historical messages of the linked internal application,
//   - the linked internal application itself (ownership guarded),
//   - the plugin configuration row (including its YAML config and plugin
//     storage bytes and webhook token).
//
// The whole operation runs in a single database transaction: either every
// row is deleted or nothing is, so a database failure can never leave a
// "plugin config deleted but its application still exists" state.
func (d *GormDatabase) ResetPluginData(modulePath string, userID uint, scopeToUser bool) (*model.PluginResetReport, error) {
	report := &model.PluginResetReport{
		ModulePath: modulePath,
		Targets:    make([]model.PluginResetTargetResult, 0),
	}

	err := d.DB.Transaction(func(tx *gorm.DB) error {
		query := tx.Model(&model.PluginConf{}).Where("module_path = ?", modulePath)
		if scopeToUser {
			query = query.Where("user_id = ?", userID)
		}

		var confs []*model.PluginConf
		if err := query.Order("id ASC").Find(&confs).Error; err != nil {
			return err
		}

		for _, conf := range confs {
			target := model.PluginResetTargetResult{
				PluginConfID:  conf.ID,
				UserID:        conf.UserID,
				ApplicationID: conf.ApplicationID,
			}

			if conf.ApplicationID != 0 {
				var messageCount int64
				if err := tx.Model(&model.Message{}).
					Where("application_id = ?", conf.ApplicationID).
					Count(&messageCount).Error; err != nil {
					return err
				}
				if messageCount > 0 {
					if err := tx.Where("application_id = ?", conf.ApplicationID).
						Delete(&model.Message{}).Error; err != nil {
						return err
					}
				}
				target.DeletedMessages = messageCount
				report.DeletedMessages += messageCount

				// Ownership guard: never delete an application that does not
				// belong to the owner of this plugin configuration.
				appResult := tx.Where("id = ? AND user_id = ?", conf.ApplicationID, conf.UserID).
					Delete(&model.Application{})
				if appResult.Error != nil {
					return appResult.Error
				}
				target.ApplicationDeleted = appResult.RowsAffected > 0
				if target.ApplicationDeleted {
					report.DeletedApplications++
				}
			}

			// Scope guard on the configuration row as well.
			confResult := tx.Where("id = ? AND user_id = ? AND module_path = ?",
				conf.ID, conf.UserID, modulePath).
				Delete(&model.PluginConf{})
			if confResult.Error != nil {
				return confResult.Error
			}
			if confResult.RowsAffected == 0 {
				return fmt.Errorf("plugin configuration %d was modified concurrently and was not deleted", conf.ID)
			}

			report.DeletedConfs++
			report.Targets = append(report.Targets, target)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	return report, nil
}
