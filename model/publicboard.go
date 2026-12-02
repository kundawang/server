package model

import "time"

// PublicBoard is the explicitly published, read-only anonymous board of one
// Application. A row exists exactly while the application owner has published
// a board. The Token is a high-entropy capability embedded in the board
// address: anyone holding the address may read the board's public history and
// real-time stream, but nothing else. Rotating the token or deleting the row
// invalidates every old link and closes every connected board stream.
//
// The token and the row are never serialized in owner or public responses;
// the token is only returned through the owner board management endpoints.
//
// swagger:model PublicBoard
type PublicBoard struct {
	// The board id.
	//
	// read only: true
	ID uint `gorm:"primaryKey;autoIncrement" json:"-"`
	// The application this board belongs to. One board per application.
	ApplicationID uint `gorm:"uniqueIndex:uix_public_boards_application" json:"-"`
	// The secret capability token used in the public board URL.
	Token string `gorm:"type:varchar(128);uniqueIndex:uix_public_boards_token" json:"-"`
	// The date the board was first published.
	CreatedAt time.Time `json:"createdAt"`
	// The date the board was last updated (e.g. token rotation).
	UpdatedAt time.Time `json:"updatedAt"`
}

// PublicBoardStatus is the owner-facing representation of an application's
// public board configuration.
//
// swagger:model PublicBoardStatus
type PublicBoardStatus struct {
	// Whether the public board is currently published.
	//
	// required: true
	// example: true
	Published bool `json:"published"`
	// The board capability token. Empty when the board is not published.
	// Treat it as a secret: it grants anonymous read access to the board.
	//
	// read only: true
	// example: pb_a1b2c3...
	Token string `json:"token,omitempty"`
	// The relative, read-only board page address.
	//
	// read only: true
	// example: /board/pb_a1b2c3...
	URL string `json:"url,omitempty"`
	// The relative JSON history endpoint of the board.
	//
	// read only: true
	// example: /board/pb_a1b2c3.../messages
	MessagesURL string `json:"messagesUrl,omitempty"`
	// The relative WebSocket stream endpoint of the board.
	//
	// read only: true
	// example: /board/pb_a1b2c3.../stream
	StreamURL string `json:"streamUrl,omitempty"`
}

// PublicBoardInfo is the anonymous metadata shown on a public board. It only
// carries display-safe application fields: no token, user id, settings or
// any other application's data.
//
// swagger:model PublicBoardInfo
type PublicBoardInfo struct {
	// The application name shown on the board.
	//
	// required: true
	// example: Duty Room Alerts
	Name string `json:"name"`
	// The application description shown on the board.
	//
	// example: Public alerts for the operations duty room
	Description string `json:"description"`
	// A ready-to-use image URL (served without authentication).
	//
	// required: true
	// example: /image/abc123.png
	Image string `json:"image"`
}

// PublicMessage is the sanitized message representation served by a public
// board (both the history API and the real-time WebSocket). It intentionally
// omits Extras: extras may contain tokens, internal identifiers or other
// sensitive machine data and must never reach anonymous visitors.
//
// swagger:model PublicMessage
type PublicMessage struct {
	// The message id.
	//
	// read only: true
	// required: true
	// example: 25
	ID uint `json:"id"`
	// The id of the application whose board serves this message.
	//
	// read only: true
	// required: true
	// example: 5
	ApplicationID uint `json:"appid"`
	// The message title.
	//
	// required: true
	// example: **Backup** was successfully finished.
	Title string `json:"title"`
	// The message body (Markdown, HTML is not allowed).
	//
	// required: true
	// example: **Backup** was successfully finished.
	Message string `json:"message"`
	// The priority of the message.
	//
	// required: true
	// example: 4
	Priority int `json:"priority"`
	// The date the message was created.
	//
	// read only: true
	// required: true
	// example: 2018-02-27T19:36:10.5045044+01:00
	Date time.Time `json:"date"`
}

// PublicPagedMessages is a page of public board messages.
//
// swagger:model PublicPagedMessages
type PublicPagedMessages struct {
	// The paging information.
	//
	// read only: true
	// required: true
	Paging Paging `json:"paging"`
	// The public messages of the page.
	//
	// read only: true
	// required: true
	Messages []*PublicMessage `json:"messages"`
}
