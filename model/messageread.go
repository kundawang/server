package model

import (
	"time"
)

// MessageReadState persists the per-user read state of a single message.
//
// A message belongs to exactly one application and therefore to exactly one
// user, but read state is recorded against (UserID, MessageID) explicitly so
// that read state can never be shared or leaked between users (or between
// applications of the same user). The auto-increment ID is the monotonic
// cursor of the per-user read-change feed: clients reconnect and fetch rows
// with ID greater than the last cursor they processed.
type MessageReadState struct {
	ID        uint `gorm:"primaryKey;autoIncrement"`
	UserID    uint `gorm:"uniqueIndex:idx_message_read_user_message,priority:1;index:idx_message_read_user_id"`
	MessageID uint `gorm:"uniqueIndex:idx_message_read_user_message,priority:2;index:idx_message_read_message_id"`
	ReadAt    time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// MessageReadExternal is the API representation of a single per-user read
// state entry.
//
// swagger:model MessageRead
type MessageReadExternal struct {
	// The id of the message whose read state is represented.
	//
	// read only: true
	// required: true
	// example: 25
	MessageID uint `json:"messageId"`
	// The time at which the message was marked as read.
	//
	// read only: true
	// required: true
	// example: 2026-12-03T19:36:10.5045044+01:00
	ReadAt time.Time `json:"readAt"`
	// The monotonic read-change cursor (the internal read-state row id).
	// Use this as the `since` value when catching up after a reconnect.
	//
	// read only: true
	// required: true
	// example: 42
	Cursor uint `json:"cursor"`
}

// MarkMessagesReadRequest is the body of the bulk mark-read endpoint.
//
// swagger:model MarkMessagesReadRequest
type MarkMessagesReadRequest struct {
	// The ids of the messages to mark as read. Every id must belong to an
	// application owned by the authenticated user; marking is idempotent:
	// messages that were already read are not changed and do not produce a
	// new realtime event.
	//
	// required: true
	// example: [25, 26]
	IDs []uint `json:"ids" form:"ids"`
	// Alternative spelling for the message ids, accepted for convenience.
	//
	// example: [25, 26]
	MessageIDs []uint `json:"messageIds" form:"messageIds"`
	// A single message id, accepted for convenience.
	//
	// example: 25
	ID uint `json:"id" form:"id"`
}

// MarkMessagesReadResponse is returned after marking messages read.
//
// swagger:model MarkMessagesReadResponse
type MarkMessagesReadResponse struct {
	// The resulting read states for the requested messages, ordered by
	// cursor ascending.
	//
	// read only: true
	// required: true
	Reads []*MessageReadExternal `json:"reads"`
	// The highest cursor among the returned read states.
	//
	// read only: true
	// required: true
	// example: 42
	Cursor uint `json:"cursor"`
}

// PagedMessageReads is the cursor-paged read-change feed used to catch up
// read state after a reconnect.
//
// swagger:model PagedMessageReads
type PagedMessageReads struct {
	// The paging information. The `since` cursor is the id of the last
	// returned read-state row; pass it back as `since` to fetch newer changes.
	//
	// read only: true
	// required: true
	Paging Paging `json:"paging"`
	// The read-state changes, ordered by cursor ascending.
	//
	// read only: true
	// required: true
	Reads []*MessageReadExternal `json:"reads"`
}

// MessageReadEventName is the discriminator of the realtime read-sync event
// pushed over the existing WebSocket stream. Unlike MessageExternal events
// (which keep their historical top-level shape), read events carry this
// explicit name so legacy clients that only decode message events ignore
// them safely.
const MessageReadEventName = "message_read"

// MessageReadChange describes one newly persisted read-state change.
type MessageReadChange struct {
	// The id of the message that was marked read.
	MessageID uint `json:"messageId"`
	// The time at which it was marked read.
	ReadAt time.Time `json:"readAt"`
	// The read-change cursor of this change.
	Cursor uint `json:"cursor"`
}

// MessageReadEvent is the realtime payload broadcast to all connections of
// the user whose client marked messages read. It is routed strictly by
// UserID: connections of other users never receive it, even when they happen
// to own a message with the same numeric id.
//
// swagger:model MessageReadEvent
type MessageReadEvent struct {
	// Event discriminator, always "message_read".
	//
	// read only: true
	// required: true
	// example: message_read
	Event string `json:"event"`
	// The id of the user whose read state changed.
	//
	// read only: true
	// required: true
	// example: 1
	UserID uint `json:"userId"`
	// The latest cursor after this batch of changes.
	//
	// read only: true
	// required: true
	// example: 7
	Cursor uint `json:"cursor"`
	// The newly created read-state changes. Idempotent re-marks produce no
	// event because they create no changes.
	//
	// read only: true
	// required: true
	Changes []MessageReadChange `json:"changes"`
}
