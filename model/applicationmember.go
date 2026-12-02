package model

import "time"

// ApplicationMember Model
//
// An ApplicationMember grants a non-owner user read-only access to an
// application: the user receives the application's messages over the
// WebSocket stream and can read its message history, but cannot change
// application settings, publish with the application token or manage
// members.
//
// swagger:model ApplicationMember
type ApplicationMember struct {
	// The application id the membership belongs to.
	//
	// read only: true
	// required: true
	// example: 5
	ApplicationID uint `gorm:"primaryKey;index:idx_application_members_user_id,priority:1" json:"appid"`
	// The id of the user that is a member of the application.
	//
	// required: true
	// example: 3
	UserID uint `gorm:"primaryKey;index:idx_application_members_user_id,priority:2" json:"userId" form:"userId" query:"userId" binding:"required"`
	// The name of the user that is a member of the application.
	//
	// read only: true
	// example: unicorn
	UserName string `gorm:"->" json:"userName"`
	// The date the membership was created.
	//
	// read only: true
	// required: true
	// example: 2019-01-01T00:00:00Z
	CreatedAt time.Time `json:"createdAt"`
}
