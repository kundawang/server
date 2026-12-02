package model

import (
	"time"
)

// MessageRetractedEventType is the discriminator of the WebSocket event which
// tells connected clients that a message was retracted and must be removed.
// Message events keep their historical shape (see MessageExternal) and carry
// no discriminator, so clients can distinguish both event kinds by the
// presence of this field.
const MessageRetractedEventType = "message_retracted"

// MessageRetraction is the persisted tombstone of a retracted message.
//
// The message itself is deleted (including its content), the tombstone only
// keeps the identifiers and the time of the retraction. Its auto-increment ID
// is the monotonic cursor of the retraction feed: clients remember the cursor
// of the last retraction they processed and request everything after it after
// a reconnect.
type MessageRetraction struct {
	ID            uint `gorm:"primaryKey;autoIncrement"`
	MessageID     uint `gorm:"uniqueIndex:uix_message_retractions_message_id;index"`
	ApplicationID uint
	UserID        uint `gorm:"index:idx_message_retractions_user_id"`
	RetractedAt   time.Time
}

// ToExternal converts the tombstone into the realtime event representation.
func (m *MessageRetraction) ToExternal() *MessageRetractionExternal {
	if m == nil {
		return nil
	}
	return &MessageRetractionExternal{
		Type:          MessageRetractedEventType,
		ID:            m.MessageID,
		ApplicationID: m.ApplicationID,
		RetractedAt:   m.RetractedAt,
		Cursor:        m.ID,
	}
}

// MessageRetractionExternal Model
//
// MessageRetractionExternal is sent over the WebSocket stream when a message
// was retracted. It deliberately contains no message content, title, extras
// or priority, so the original body is never exposed again.
//
// swagger:model MessageRetraction
type MessageRetractionExternal struct {
	// The event type, always "message_retracted". This distinguishes the
	// event from regular message events, which have no such field.
	//
	// read only: true
	// required: true
	// example: message_retracted
	Type string `json:"type"`
	// The id of the retracted message.
	//
	// read only: true
	// required: true
	// example: 25
	ID uint `json:"id"`
	// The application id that sent the retracted message.
	//
	// read only: true
	// required: true
	// example: 5
	ApplicationID uint `json:"appid"`
	// The time at which the message was retracted.
	//
	// read only: true
	// required: true
	// example: 2018-02-27T19:36:10.5045044+01:00
	RetractedAt time.Time `json:"retractedAt"`
	// The monotonic retraction cursor. Pass this as the "since" value when
	// reconnecting to the stream to receive retractions that happened while
	// the client was offline.
	//
	// read only: true
	// required: true
	// example: 7
	Cursor uint `json:"cursor"`
}

// PagedMessageRetractions Model
//
// Wrapper for the paging and the retraction tombstones.
//
// swagger:model PagedMessageRetractions
type PagedMessageRetractions struct {
	// The paging of the retractions. The "since" cursor is the cursor of the
	// last returned retraction, pass it back to fetch newer retractions.
	//
	// read only: true
	// required: true
	Paging Paging `json:"paging"`
	// The retractions.
	//
	// read only: true
	// required: true
	Retractions []*MessageRetractionExternal `json:"retractions"`
}
