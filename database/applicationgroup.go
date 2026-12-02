package database

import (
	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetApplicationGroupByID returns the application group for the given id or nil.
// The caller is responsible for checking the group belongs to the requesting user.
func (d *GormDatabase) GetApplicationGroupByID(id uint) (*model.ApplicationGroup, error) {
	group := new(model.ApplicationGroup)
	err := d.DB.Where("id = ?", id).Find(group).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if group.ID == id {
		return group, err
	}
	return nil, err
}

// GetApplicationGroupsByUser returns all groups owned by the user ordered by id.
func (d *GormDatabase) GetApplicationGroupsByUser(userID uint) ([]*model.ApplicationGroup, error) {
	var groups []*model.ApplicationGroup
	err := d.DB.Where("user_id = ?", userID).Order("id ASC").Find(&groups).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return groups, err
}

// CreateApplicationGroup creates a user owned application group.
func (d *GormDatabase) CreateApplicationGroup(group *model.ApplicationGroup) error {
	return d.DB.Create(group).Error
}

// UpdateApplicationGroup updates an application group.
func (d *GormDatabase) UpdateApplicationGroup(group *model.ApplicationGroup) error {
	return d.updateExisting(group)
}

// DeleteApplicationGroupByID deletes a group and all of its associations.
// Applications and their messages are untouched: messages remain stored once
// under their originating application.
func (d *GormDatabase) DeleteApplicationGroupByID(id uint) error {
	return d.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("group_id = ?", id).Delete(&model.ApplicationGroupMember{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&model.ApplicationGroup{}).Error
	})
}

// AddApplicationToGroup associates an application with a group. The association
// is idempotent: adding the same pair twice succeeds.
func (d *GormDatabase) AddApplicationToGroup(groupID, applicationID uint) error {
	member := &model.ApplicationGroupMember{GroupID: groupID, ApplicationID: applicationID}
	return d.DB.Clauses(clause.OnConflict{DoNothing: true}).Create(member).Error
}

// RemoveApplicationFromGroup removes the association between an application
// and a group. Removing a non-existing association is not an error.
func (d *GormDatabase) RemoveApplicationFromGroup(groupID, applicationID uint) error {
	return d.DB.Where("group_id = ? AND application_id = ?", groupID, applicationID).
		Delete(&model.ApplicationGroupMember{}).Error
}

// SetApplicationGroups replaces the complete group membership set of an
// application. The provided group ids must already be validated to belong to
// the application owner.
func (d *GormDatabase) SetApplicationGroups(applicationID uint, groupIDs []uint) error {
	unique := make([]uint, 0, len(groupIDs))
	seen := make(map[uint]struct{}, len(groupIDs))
	for _, id := range groupIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return d.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("application_id = ?", applicationID).
			Delete(&model.ApplicationGroupMember{}).Error; err != nil {
			return err
		}
		for _, groupID := range unique {
			member := &model.ApplicationGroupMember{GroupID: groupID, ApplicationID: applicationID}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(member).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// GetGroupIDsByApplication returns the ids of all groups an application is
// associated with, ordered by group id.
func (d *GormDatabase) GetGroupIDsByApplication(applicationID uint) ([]uint, error) {
	var groupIDs []uint
	err := d.DB.Model(&model.ApplicationGroupMember{}).
		Where("application_id = ?", applicationID).
		Order("group_id ASC").
		Pluck("group_id", &groupIDs).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return groupIDs, err
}

// GetGroupIDsByApplications returns the group ids for the given applications
// keyed by application id. Applications without groups are absent from the map.
func (d *GormDatabase) GetGroupIDsByApplications(applicationIDs []uint) (map[uint][]uint, error) {
	result := make(map[uint][]uint)
	if len(applicationIDs) == 0 {
		return result, nil
	}
	var members []*model.ApplicationGroupMember
	if err := d.DB.Where("application_id IN ?", applicationIDs).
		Order("group_id ASC").
		Find(&members).Error; err != nil && err != gorm.ErrRecordNotFound {
		return nil, err
	}
	for _, member := range members {
		result[member.ApplicationID] = append(result[member.ApplicationID], member.GroupID)
	}
	return result, nil
}

// GetApplicationIDsByGroup returns the ids of all applications associated with
// the given group, ordered by application id.
func (d *GormDatabase) GetApplicationIDsByGroup(groupID uint) ([]uint, error) {
	var applicationIDs []uint
	err := d.DB.Model(&model.ApplicationGroupMember{}).
		Where("group_id = ?", groupID).
		Order("application_id ASC").
		Pluck("application_id", &applicationIDs).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return applicationIDs, err
}

// GetApplicationGroupMembershipsByUser returns all associations belonging to
// groups owned by the given user. Used to enrich group listings in one query.
func (d *GormDatabase) GetApplicationGroupMembershipsByUser(userID uint) ([]*model.ApplicationGroupMember, error) {
	var members []*model.ApplicationGroupMember
	err := d.DB.Table("application_group_members AS m").
		Joins("JOIN application_groups AS g ON g.id = m.group_id").
		Where("g.user_id = ?", userID).
		Order("m.group_id ASC, m.application_id ASC").
		Find(&members).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return members, err
}

// GetMessagesByUserGroupSince returns limited messages from applications that
// are associated with any of the given groups and owned by the user.
// If since is 0 it is ignored. DISTINCT prevents duplicate rows when an
// application belongs to more than one of the selected groups.
func (d *GormDatabase) GetMessagesByUserGroupSince(userID uint, groupIDs []uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.DB.Distinct("messages.*").
		Table("messages").
		Joins("JOIN applications ON applications.id = messages.application_id AND applications.user_id = ?", userID).
		Joins("JOIN application_group_members AS m ON m.application_id = messages.application_id").
		Joins("JOIN application_groups AS g ON g.id = m.group_id AND g.user_id = ?", userID).
		Where("m.group_id IN ?", groupIDs).
		Order("messages.id DESC").
		Limit(limit)
	if since != 0 {
		db = db.Where("messages.id < ?", since)
	}
	err := db.Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}
