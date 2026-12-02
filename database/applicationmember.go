package database

import (
	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetApplicationMembers returns all memberships of the given application.
func (d *GormDatabase) GetApplicationMembers(applicationID uint) ([]*model.ApplicationMember, error) {
	members := make([]*model.ApplicationMember, 0)
	err := d.DB.
		Table("application_members").
		Select("application_members.application_id, application_members.user_id, application_members.created_at, users.name AS user_name").
		Joins("JOIN users ON users.id = application_members.user_id").
		Where("application_members.application_id = ?", applicationID).
		Order("application_members.user_id ASC").
		Scan(&members).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return members, err
}

// GetApplicationMember returns the membership for the given application and
// user or nil if it does not exist.
func (d *GormDatabase) GetApplicationMember(applicationID, userID uint) (*model.ApplicationMember, error) {
	member := new(model.ApplicationMember)
	err := d.DB.Where("application_id = ? AND user_id = ?", applicationID, userID).Take(member).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return member, nil
}

// CreateApplicationMember creates a membership for the given application and user.
func (d *GormDatabase) CreateApplicationMember(member *model.ApplicationMember) error {
	return d.DB.Create(member).Error
}

// DeleteApplicationMember deletes the membership for the given application and user.
func (d *GormDatabase) DeleteApplicationMember(applicationID, userID uint) error {
	return d.DB.
		Where("application_id = ? AND user_id = ?", applicationID, userID).
		Delete(&model.ApplicationMember{}).Error
}

// DeleteApplicationMembersByApplication deletes all memberships of an application.
func (d *GormDatabase) DeleteApplicationMembersByApplication(applicationID uint) error {
	return d.DB.
		Where("application_id = ?", applicationID).
		Delete(&model.ApplicationMember{}).Error
}

// DeleteApplicationMembersByUser deletes all memberships held by a user.
func (d *GormDatabase) DeleteApplicationMembersByUser(userID uint) error {
	return d.DB.
		Where("user_id = ?", userID).
		Delete(&model.ApplicationMember{}).Error
}

// GetApplicationMemberUserIDs returns the ids of all users which are members
// of the given application.
func (d *GormDatabase) GetApplicationMemberUserIDs(applicationID uint) ([]uint, error) {
	var userIDs []uint
	err := d.DB.
		Model(&model.ApplicationMember{}).
		Where("application_id = ?", applicationID).
		Pluck("user_id", &userIDs).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return userIDs, err
}

// GetSharedApplicationIDsForUser returns the ids of all applications which are
// shared with the given user (the user is a member but not the owner).
func (d *GormDatabase) GetSharedApplicationIDsForUser(userID uint) ([]uint, error) {
	var applicationIDs []uint
	err := d.DB.
		Model(&model.ApplicationMember{}).
		Where("user_id = ?", userID).
		Pluck("application_id", &applicationIDs).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return applicationIDs, err
}
