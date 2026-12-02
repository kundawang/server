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

// CreateMessage creates a message together with its client targets (if any) atomically.
func (d *GormDatabase) CreateMessage(message *model.Message) error {
	return d.DB.Transaction(func(tx *gorm.DB) error {
		message.Targeted = len(message.ClientIDs) > 0
		if err := tx.Create(message).Error; err != nil {
			return err
		}
		if len(message.ClientIDs) == 0 {
			return nil
		}
		targets := make([]model.MessageClient, len(message.ClientIDs))
		for i, clientID := range message.ClientIDs {
			targets[i] = model.MessageClient{MessageID: message.ID, ClientID: clientID}
		}
		return tx.Create(&targets).Error
	})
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

// GetMessagesByUserSince returns limited messages from a user which are visible to the given client.
// Messages targeted at specific clients are only returned when clientID is one of the targets.
// A clientID of 0 (no client authentication) only sees untargeted (broadcast) messages.
// If since is 0 it will be ignored.
func (d *GormDatabase) GetMessagesByUserSince(userID uint, clientID uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.DB.Joins("JOIN applications ON applications.user_id = ?", userID).
		Where("messages.application_id = applications.id").
		Scopes(visibleToClient(clientID)).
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

// GetMessagesByApplicationSince returns limited messages from an application which are visible to the given client.
// Messages targeted at specific clients are only returned when clientID is one of the targets.
// A clientID of 0 (no client authentication) only sees untargeted (broadcast) messages.
// If since is 0 it will be ignored.
func (d *GormDatabase) GetMessagesByApplicationSince(appID uint, clientID uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.DB.Where("application_id = ?", appID).Scopes(visibleToClient(clientID)).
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

// visibleToClient filters messages to those visible for the given client:
// untargeted messages are visible to everyone, targeted messages only to their targets.
func visibleToClient(clientID uint) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("NOT messages.targeted OR EXISTS (SELECT 1 FROM message_clients WHERE message_clients.message_id = messages.id AND message_clients.client_id = ?)", clientID)
	}
}

// DeleteMessageByID deletes a message by its id.
func (d *GormDatabase) DeleteMessageByID(id uint) error {
	return d.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("message_id = ?", id).Delete(&model.MessageClient{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&model.Message{}).Error
	})
}

// DeleteMessagesByApplication deletes all messages from an application.
func (d *GormDatabase) DeleteMessagesByApplication(applicationID uint) error {
	return d.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("message_id IN (SELECT id FROM messages WHERE application_id = ?)", applicationID).
			Delete(&model.MessageClient{}).Error; err != nil {
			return err
		}
		return tx.Where("application_id = ?", applicationID).Delete(&model.Message{}).Error
	})
}

// DeleteMessagesByUser deletes all messages from a user.
func (d *GormDatabase) DeleteMessagesByUser(userID uint) error {
	app, _ := d.GetApplicationsByUser(userID)
	for _, app := range app {
		d.DeleteMessagesByApplication(app.ID)
	}
	return nil
}
