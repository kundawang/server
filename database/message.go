package database

import (
	"sort"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetMessageByID returns the messages for the given id or nil.
func (d *GormDatabase) GetMessageByID(id uint) (*model.Message, error) {
	msg := new(model.Message)
	err := d.msg().Find(msg, id).Error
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
	return d.msg().Create(message).Error
}

// GetMessagesByUser returns all messages from a user.
func (d *GormDatabase) GetMessagesByUser(userID uint) ([]*model.Message, error) {
	return d.messagesByUser(userID, 0, 0)
}

// GetMessagesByUserSince returns limited messages from a user.
// If since is 0 it will be ignored.
func (d *GormDatabase) GetMessagesByUserSince(userID uint, limit int, since uint) ([]*model.Message, error) {
	return d.messagesByUser(userID, limit, since)
}

// messagesByUser returns messages belonging to applications of the user.
// A limit of 0 returns all messages.
func (d *GormDatabase) messagesByUser(userID uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	if d.Messages == nil {
		db := d.DB.Joins("JOIN applications ON applications.user_id = ?", userID).
			Where("messages.application_id = applications.id").Order("messages.id desc")
		if limit > 0 {
			db = db.Limit(limit)
		}
		if since != 0 {
			db = db.Where("messages.id < ?", since)
		}
		err := db.Find(&messages).Error
		if err == gorm.ErrRecordNotFound {
			err = nil
		}
		return messages, err
	}

	// Messages live in a separate database, so the application ownership must
	// be resolved in the main database first.
	var appIDs []uint
	err := d.DB.Model(new(model.Application)).Where("user_id = ?", userID).Pluck("id", &appIDs).Error
	if err != nil {
		return nil, err
	}
	if len(appIDs) == 0 {
		return messages, nil
	}

	// Query the application IDs in chunks. A single IN clause with every
	// application of a user could exceed SQLite's bound-parameter limit for
	// users with many applications. Each chunk returns at most limit messages,
	// so collecting the chunk results and sorting them again yields the
	// correct global page.
	const appChunk = 500
	for start := 0; start < len(appIDs); start += appChunk {
		end := start + appChunk
		if end > len(appIDs) {
			end = len(appIDs)
		}
		var chunk []*model.Message
		db := d.msg().Where("application_id IN ?", appIDs[start:end]).Order("messages.id desc")
		if limit > 0 {
			db = db.Limit(limit)
		}
		if since != 0 {
			db = db.Where("messages.id < ?", since)
		}
		if err := db.Find(&chunk).Error; err != nil && err != gorm.ErrRecordNotFound {
			return nil, err
		}
		messages = append(messages, chunk...)
	}

	sort.Slice(messages, func(i, j int) bool { return messages[i].ID > messages[j].ID })
	if limit > 0 && len(messages) > limit {
		messages = messages[:limit]
	}
	return messages, nil
}

// GetMessagesByApplication returns all messages from an application.
func (d *GormDatabase) GetMessagesByApplication(tokenID uint) ([]*model.Message, error) {
	var messages []*model.Message
	err := d.msg().Where("application_id = ?", tokenID).Order("messages.id desc").Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByApplicationSince returns limited messages from an application.
// If since is 0 it will be ignored.
func (d *GormDatabase) GetMessagesByApplicationSince(appID uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.msg().Where("application_id = ?", appID).Order("messages.id desc").Limit(limit)
	if since != 0 {
		db = db.Where("messages.id < ?", since)
	}
	err := db.Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// DeleteMessageByID deletes a message by its id.
func (d *GormDatabase) DeleteMessageByID(id uint) error {
	return d.msg().Where("id = ?", id).Delete(&model.Message{}).Error
}

// DeleteMessagesByApplication deletes all messages from an application.
func (d *GormDatabase) DeleteMessagesByApplication(applicationID uint) error {
	return d.msg().Where("application_id = ?", applicationID).Delete(&model.Message{}).Error
}

// DeleteMessagesByUser deletes all messages from a user.
func (d *GormDatabase) DeleteMessagesByUser(userID uint) error {
	app, _ := d.GetApplicationsByUser(userID)
	for _, app := range app {
		if err := d.DeleteMessagesByApplication(app.ID); err != nil {
			return err
		}
	}
	return nil
}
