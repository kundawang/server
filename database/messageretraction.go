package database

import (
	"errors"
	"time"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetMessageRetractionByMessageID returns the retraction tombstone of the given
// message or nil when the message was never retracted.
func (d *GormDatabase) GetMessageRetractionByMessageID(messageID uint) (*model.MessageRetraction, error) {
	retraction := new(model.MessageRetraction)
	err := d.DB.Where("message_id = ?", messageID).Find(retraction).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if retraction.ID == 0 {
		return nil, nil
	}
	return retraction, nil
}

// GetMessageRetractionsByUserSince returns the retractions of messages owned by
// the given user which happened after the given cursor, ordered by ascending
// cursor. If since is 0 the complete feed is returned.
func (d *GormDatabase) GetMessageRetractionsByUserSince(userID uint, limit int, since uint) ([]*model.MessageRetraction, error) {
	var retractions []*model.MessageRetraction
	db := d.DB.Where("user_id = ?", userID).Order("id asc").Limit(limit)
	if since != 0 {
		db = db.Where("id > ?", since)
	}
	err := db.Find(&retractions).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return retractions, err
}

// RetractMessage atomically records a retraction tombstone and deletes the
// message including its content.
//
// The returned boolean reports whether the tombstone was created by this call.
// Repeated retractions of the same message are idempotent: they return the
// existing tombstone and false, so callers can suppress duplicate realtime
// events. The returned retraction is nil when the message neither exists nor
// was retracted for the given user, which callers must treat as "not found" so
// ids of other users can not be probed.
func (d *GormDatabase) RetractMessage(messageID, userID uint, retractedAt time.Time) (*model.MessageRetraction, bool, error) {
	var retraction *model.MessageRetraction
	created := false
	conflicted := false
	err := d.DB.Transaction(func(tx *gorm.DB) error {
		message := new(model.Message)
		if err := tx.Find(message, messageID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		if messageID != 0 && message.ID == messageID {
			owned, err := isMessageOwnedByUser(tx, message, userID)
			if err != nil {
				return err
			}
			if !owned {
				// Do not create a tombstone for messages of other users, so
				// their existence and ids can not be probed.
				return nil
			}
			candidate := &model.MessageRetraction{
				MessageID:     message.ID,
				ApplicationID: message.ApplicationID,
				UserID:        userID,
				RetractedAt:   retractedAt,
			}
			res := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "message_id"}},
				DoNothing: true,
			}).Create(candidate)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 1 {
				created = true
				retraction = candidate
			} else {
				// A concurrent request won the insert. Its transaction may not
				// be committed yet, so the tombstone can be invisible here.
				conflicted = true
			}
			// Deleting is idempotent: a concurrent retraction may already
			// have removed the row.
			if err := tx.Where("id = ?", messageID).Delete(&model.Message{}).Error; err != nil {
				return err
			}
		}

		if retraction != nil {
			return nil
		}
		// The message is gone. Return the existing tombstone for idempotent
		// repeats, but only when it belongs to the authenticated user.
		existing := new(model.MessageRetraction)
		if err := tx.Where("message_id = ?", messageID).Find(existing).Error; err != nil {
			return err
		}
		if existing.ID != 0 && existing.UserID == userID {
			retraction = existing
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if retraction == nil && conflicted {
		// Under REPEATABLE READ (MySQL) or when the winning transaction is not
		// committed yet, the tombstone is invisible inside our snapshot. Look
		// it up again outside the transaction so concurrent repeated retractions
		// converge to the same result.
		for attempt := 0; attempt < 5 && retraction == nil; attempt++ {
			if attempt > 0 {
				time.Sleep(10 * time.Millisecond)
			}
			existing, lookupErr := d.GetMessageRetractionByMessageID(messageID)
			if lookupErr != nil {
				return nil, false, lookupErr
			}
			if existing != nil && existing.UserID == userID {
				retraction = existing
			}
		}
	}
	return retraction, created, nil
}

// isMessageOwnedByUser reports whether the message belongs to an application of
// the given user.
func isMessageOwnedByUser(tx *gorm.DB, message *model.Message, userID uint) (bool, error) {
	app := new(model.Application)
	if err := tx.Find(app, message.ApplicationID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	return app.ID == message.ApplicationID && app.UserID == userID, nil
}

// RetractMessagesByUser retracts all messages of the given user and returns the
// tombstones created by this call so the caller can notify connected clients.
func (d *GormDatabase) RetractMessagesByUser(userID uint, retractedAt time.Time) ([]*model.MessageRetraction, error) {
	return d.retractMessages(retractedAt, userID,
		"messages.application_id IN (SELECT id FROM applications WHERE user_id = ?)", userID)
}

// RetractMessagesByApplication retracts all messages of the given application
// and returns the tombstones created by this call.
func (d *GormDatabase) RetractMessagesByApplication(applicationID uint, retractedAt time.Time) ([]*model.MessageRetraction, error) {
	var userID uint
	if err := d.DB.Model(new(model.Application)).Select("user_id").Where("id = ?", applicationID).Scan(&userID).Error; err != nil {
		return nil, err
	}
	if userID == 0 {
		return nil, nil
	}
	return d.retractMessages(retractedAt, userID, "messages.application_id = ?", applicationID)
}

// retractMessages creates tombstones for all messages matching the condition and
// deletes them in one transaction.
func (d *GormDatabase) retractMessages(retractedAt time.Time, userID uint, condition string, arg any) ([]*model.MessageRetraction, error) {
	var created []*model.MessageRetraction
	err := d.DB.Transaction(func(tx *gorm.DB) error {
		var messages []*model.Message
		if err := tx.Where(condition, arg).Find(&messages).Error; err != nil {
			return err
		}
		for _, message := range messages {
			candidate := &model.MessageRetraction{
				MessageID:     message.ID,
				ApplicationID: message.ApplicationID,
				UserID:        userID,
				RetractedAt:   retractedAt,
			}
			res := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "message_id"}},
				DoNothing: true,
			}).Create(candidate)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 1 {
				created = append(created, candidate)
			}
			if err := tx.Where("id = ?", message.ID).Delete(&model.Message{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}
