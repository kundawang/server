package database

import (
	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetMessageByID returns the messages for the given id or nil.
func (d *GormDatabase) GetMessageByID(id uint) (*model.Message, error) {
	msg := new(model.Message)
	err := d.DB.Find(msg, id).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if msg.ID == id {
		return msg, err
	}
	return nil, err
}

// CreateMessage creates a message.
func (d *GormDatabase) CreateMessage(message *model.Message) error {
	return d.DB.Create(message).Error
}

// GetMessagesByUser returns all messages from a user.
func (d *GormDatabase) GetMessagesByUser(userID uint) ([]*model.Message, error) {
	var messages []*model.Message
	err := d.DB.Joins("JOIN applications ON applications.user_id = ?", userID).
		Where("messages.application_id = applications.id").Order("messages.id desc").Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByUserSince returns limited messages from a user.
// If since is 0 it will be ignored. Only messages matching the given archived
// state are returned.
func (d *GormDatabase) GetMessagesByUserSince(userID uint, limit int, since uint, archived bool) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.DB.Joins("JOIN applications ON applications.user_id = ?", userID).
		Where("messages.application_id = applications.id").
		Where("messages.archived = ?", archived).
		Order("messages.id desc").Limit(limit)
	if since != 0 {
		db = db.Where("messages.id < ?", since)
	}
	err := db.Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByApplication returns all messages from an application.
func (d *GormDatabase) GetMessagesByApplication(tokenID uint) ([]*model.Message, error) {
	var messages []*model.Message
	err := d.DB.Where("application_id = ?", tokenID).Order("messages.id desc").Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByApplicationSince returns limited messages from an application.
// If since is 0 it will be ignored. Only messages matching the given archived
// state are returned.
func (d *GormDatabase) GetMessagesByApplicationSince(appID uint, limit int, since uint, archived bool) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.DB.Where("application_id = ?", appID).
		Where("archived = ?", archived).
		Order("messages.id desc").Limit(limit)
	if since != 0 {
		db = db.Where("messages.id < ?", since)
	}
	err := db.Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// SetMessageArchived sets the archived state of the message with the given id.
// The update is idempotent: setting an already (un-)archived message to the
// same state is a no-op without producing an error.
func (d *GormDatabase) SetMessageArchived(id uint, archived bool) error {
	return d.DB.Model(&model.Message{}).Where("id = ?", id).Update("archived", archived).Error
}

// DeleteMessageByID deletes a message by its id.
func (d *GormDatabase) DeleteMessageByID(id uint) error {
	return d.DB.Where("id = ?", id).Delete(&model.Message{}).Error
}

// DeleteMessagesByApplication deletes all non-archived messages from an
// application. Archived messages are preserved.
func (d *GormDatabase) DeleteMessagesByApplication(applicationID uint) error {
	return d.DeleteMessagesByApplicationState(applicationID, false)
}

// DeleteMessagesByApplicationState deletes all messages with the given archived
// state from an application.
func (d *GormDatabase) DeleteMessagesByApplicationState(applicationID uint, archived bool) error {
	return d.DB.Where("application_id = ? AND archived = ?", applicationID, archived).Delete(&model.Message{}).Error
}

// DeleteAllMessagesByApplication deletes all messages from an application,
// including archived ones. It is used when the application itself is removed.
func (d *GormDatabase) DeleteAllMessagesByApplication(applicationID uint) error {
	return d.DB.Where("application_id = ?", applicationID).Delete(&model.Message{}).Error
}

// DeleteMessagesByUser deletes all non-archived messages from a user.
// Archived messages are preserved.
func (d *GormDatabase) DeleteMessagesByUser(userID uint) error {
	return d.DeleteMessagesByUserState(userID, false)
}

// DeleteMessagesByUserState deletes all messages with the given archived state
// from a user.
func (d *GormDatabase) DeleteMessagesByUserState(userID uint, archived bool) error {
	app, _ := d.GetApplicationsByUser(userID)
	for _, app := range app {
		d.DeleteMessagesByApplicationState(app.ID, archived)
	}
	return nil
}
