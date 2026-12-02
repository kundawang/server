package database

import (
	"time"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetOwnedMessageIDs returns the subset of messageIDs that belong to an
// application owned by userID. It is the authorization boundary for read
// state: a user may only record read state for messages it can list.
func (d *GormDatabase) GetOwnedMessageIDs(userID uint, messageIDs []uint) ([]uint, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	var ids []uint
	err := d.DB.Model(&model.Message{}).
		Joins("JOIN applications ON applications.id = messages.application_id").
		Where("applications.user_id = ? AND messages.id IN ?", userID, messageIDs).
		Pluck("messages.id", &ids).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return ids, err
}

// GetMessageReadStatesByMessages returns the persisted read states of the
// given messages for one user, ordered by the read-change cursor (row id).
// Only rows scoped to userID are ever returned.
func (d *GormDatabase) GetMessageReadStatesByMessages(userID uint, messageIDs []uint) ([]*model.MessageReadState, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	var states []*model.MessageReadState
	err := d.DB.
		Where("user_id = ? AND message_id IN ?", userID, messageIDs).
		Order("id ASC").
		Find(&states).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return states, err
}

// GetMessageReadChangesSince returns the user's read-state change feed with a
// cursor (MessageReadState.ID) strictly greater than since, ordered ascending
// so clients can apply changes in publication order. Since 0 returns the
// whole feed (up to limit).
func (d *GormDatabase) GetMessageReadChangesSince(userID, since uint, limit int) ([]*model.MessageReadState, error) {
	var states []*model.MessageReadState
	db := d.DB.Where("user_id = ?", userID).Order("id ASC").Limit(limit)
	if since != 0 {
		db = db.Where("id > ?", since)
	}
	err := db.Find(&states).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return states, err
}

// MarkMessagesRead idempotently records that the given messages were read by
// the user. The unique index on (user_id, message_id) makes repeated marks
// a no-op at the storage layer.
//
// It returns the rows that were actually created by this call (the real
// state changes, with their cursors) and all resulting read states for the
// requested message ids.
func (d *GormDatabase) MarkMessagesRead(userID uint, messageIDs []uint, readAt time.Time) (created, saved []*model.MessageReadState, err error) {
	ids := uniqueNonZeroIDs(messageIDs)
	if len(ids) == 0 {
		return nil, nil, nil
	}

	err = d.DB.Transaction(func(tx *gorm.DB) error {
		var existing []*model.MessageReadState
		if err := tx.Where("user_id = ? AND message_id IN ?", userID, ids).Find(&existing).Error; err != nil {
			return err
		}
		alreadyRead := make(map[uint]struct{}, len(existing))
		for _, state := range existing {
			alreadyRead[state.MessageID] = struct{}{}
		}

		for _, messageID := range ids {
			if _, ok := alreadyRead[messageID]; ok {
				continue
			}
			state := &model.MessageReadState{
				UserID:    userID,
				MessageID: messageID,
				ReadAt:    readAt,
			}
			// OnConflict + DoNothing keeps concurrent duplicate marks (for
			// example two devices racing) idempotent as well.
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "user_id"}, {Name: "message_id"}},
				DoNothing: true,
			}).Create(state).Error; err != nil {
				return err
			}
			if state.ID != 0 {
				created = append(created, state)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	saved, err = d.GetMessageReadStatesByMessages(userID, ids)
	if err != nil {
		return created, nil, err
	}
	return created, saved, nil
}

// DeleteMessageReadStatesByMessageIDs removes read state for the given
// message ids. Called when messages are deleted.
func (d *GormDatabase) DeleteMessageReadStatesByMessageIDs(messageIDs ...uint) error {
	ids := uniqueNonZeroIDs(messageIDs)
	if len(ids) == 0 {
		return nil
	}
	return d.DB.Where("message_id IN ?", ids).Delete(&model.MessageReadState{}).Error
}

// DeleteMessageReadStatesByApplication removes the read state of every
// message belonging to an application. It must run while the messages still
// exist (or via the messages subquery) because Gotify does not use foreign
// key cascades.
func (d *GormDatabase) DeleteMessageReadStatesByApplication(applicationID uint) error {
	messageIDs := d.DB.Model(&model.Message{}).Select("id").Where("application_id = ?", applicationID)
	return d.DB.Where("message_id IN (?)", messageIDs).Delete(&model.MessageReadState{}).Error
}

// DeleteMessageReadStatesByUser removes all read state of a user. Called when
// the user is deleted, as a safety net in addition to the per-application
// and per-message cleanup paths.
func (d *GormDatabase) DeleteMessageReadStatesByUser(userID uint) error {
	return d.DB.Where("user_id = ?", userID).Delete(&model.MessageReadState{}).Error
}

func uniqueNonZeroIDs(ids []uint) []uint {
	seen := make(map[uint]struct{}, len(ids))
	out := make([]uint, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
