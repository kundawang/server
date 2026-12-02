package model

import "time"

// ApplicationGroup Model
//
// An ApplicationGroup is a user-owned, named collection of applications.
// Groups are purely a filtering and organization layer: a message is stored
// exactly once by its originating application and keeps the application's
// ownership and permissions. Associations between applications and groups
// are many-to-many, so the same application (and therefore its messages) can
// belong to several overlapping groups.
//
// swagger:model ApplicationGroup
type ApplicationGroup struct {
	// The group id.
	//
	// read only: true
	// required: true
	// example: 3
	ID uint `gorm:"primaryKey;autoIncrement" json:"id"`
	// The id of the user that owns the group.
	//
	// read only: true
	// required: true
	// example: 1
	UserID uint `gorm:"index;uniqueIndex:uix_application_groups_user_name,priority:1" json:"-"`
	// The group name. Unique per user.
	//
	// required: true
	// example: production
	Name string `gorm:"type:varchar(191);uniqueIndex:uix_application_groups_user_name,priority:2" form:"name" query:"name" json:"name" binding:"required"`
	// The date the group was created.
	//
	// read only: true
	// required: true
	// example: 2019-01-01T00:00:00Z
	CreatedAt time.Time `json:"createdAt"`
	// The ids of the applications associated with this group.
	//
	// read only: true
	// example: [5, 7]
	AppIDs []uint `gorm:"-" json:"appIds,omitempty"`
	// The amount of applications associated with this group.
	//
	// read only: true
	// example: 2
	AppCount int `gorm:"-" json:"appCount,omitempty"`
}

// ApplicationGroupParams Model
//
// Params allowed to create or update an ApplicationGroup.
//
// swagger:model ApplicationGroupParams
type ApplicationGroupParams struct {
	// The group name.
	//
	// required: true
	// example: production
	Name string `form:"name" query:"name" json:"name" binding:"required"`
}

// SetApplicationGroupsParams Model
//
// Replaces the complete set of groups an application is associated with.
// An empty groupIds list removes the application from every group.
//
// swagger:model SetApplicationGroupsParams
type SetApplicationGroupsParams struct {
	// The ids of the groups the application should belong to. All groups
	// must be owned by the authenticated user. Duplicate ids are ignored.
	//
	// example: [3, 4]
	GroupIDs []uint `form:"groupIds" query:"groupIds" json:"groupIds"`
}

// ApplicationGroupMember is the many-to-many association between a user
// owned ApplicationGroup and an Application.
type ApplicationGroupMember struct {
	// The associated group id.
	GroupID uint `gorm:"primaryKey" json:"groupId"`
	// The associated application id.
	ApplicationID uint `gorm:"primaryKey;index:idx_application_group_members_application_id" json:"appid"`
	// The date the association was created.
	CreatedAt time.Time `json:"createdAt"`
}
