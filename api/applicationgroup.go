package api

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GroupDatabase interface for encapsulating application group database access.
type GroupDatabase interface {
	CreateApplicationGroup(group *model.ApplicationGroup) error
	GetApplicationGroupByID(id uint) (*model.ApplicationGroup, error)
	GetApplicationGroupsByUser(userID uint) ([]*model.ApplicationGroup, error)
	UpdateApplicationGroup(group *model.ApplicationGroup) error
	DeleteApplicationGroupByID(id uint) error
	AddApplicationToGroup(groupID, applicationID uint) error
	RemoveApplicationFromGroup(groupID, applicationID uint) error
	GetApplicationIDsByGroup(groupID uint) ([]uint, error)
	GetApplicationGroupMembershipsByUser(userID uint) ([]*model.ApplicationGroupMember, error)
	GetApplicationByID(id uint) (*model.Application, error)
}

// The GroupAPI provides handlers for managing user owned application groups
// and the associations between groups and applications.
type GroupAPI struct {
	DB GroupDatabase
}

// CreateGroup creates a user owned application group.
// swagger:operation POST /group group createGroup
//
// Create an application group.
//
// Groups organize the applications of the authenticated user for message
// filtering. Messages are not copied and application tokens are unchanged.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: body
//	  in: body
//	  description: the group to add
//	  required: true
//	  schema:
//	    $ref: "#/definitions/ApplicationGroupParams"
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/ApplicationGroup"
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *GroupAPI) CreateGroup(ctx *gin.Context) {
	params := model.ApplicationGroupParams{}
	if err := ctx.Bind(&params); err != nil {
		return
	}
	name := strings.TrimSpace(params.Name)
	if name == "" {
		ctx.AbortWithError(400, errors.New("group name must not be empty"))
		return
	}
	group := &model.ApplicationGroup{
		Name:   name,
		UserID: auth.GetUserID(ctx),
	}
	if err := a.DB.CreateApplicationGroup(group); err != nil {
		handleGroupError(ctx, err)
		return
	}
	ctx.JSON(200, group)
}

// GetGroups returns all application groups of the authenticated user.
// swagger:operation GET /group group getGroups
//
// Return all application groups.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      type: array
//	      items:
//	        $ref: "#/definitions/ApplicationGroup"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *GroupAPI) GetGroups(ctx *gin.Context) {
	userID := auth.GetUserID(ctx)
	groups, err := a.DB.GetApplicationGroupsByUser(userID)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	memberships, err := a.DB.GetApplicationGroupMembershipsByUser(userID)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	appsByGroup := make(map[uint][]uint, len(groups))
	for _, member := range memberships {
		appsByGroup[member.GroupID] = append(appsByGroup[member.GroupID], member.ApplicationID)
	}
	for _, group := range groups {
		group.AppIDs = appsByGroup[group.ID]
		group.AppCount = len(group.AppIDs)
	}
	ctx.JSON(200, groups)
}

// GetGroup returns a single application group.
// swagger:operation GET /group/{id} group getGroup
//
// Return an application group.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the group id
//	  required: true
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/ApplicationGroup"
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: Not Found
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *GroupAPI) GetGroup(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		group := a.requireOwnedGroup(ctx, id)
		if group == nil {
			return
		}
		appIDs, err := a.DB.GetApplicationIDsByGroup(id)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		group.AppIDs = appIDs
		group.AppCount = len(appIDs)
		ctx.JSON(200, group)
	})
}

// UpdateGroup renames an application group.
// swagger:operation PUT /group/{id} group updateGroup
//
// Update an application group name.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the group id
//	  required: true
//	  type: integer
//	  format: int64
//	- name: body
//	  in: body
//	  description: the group update
//	  required: true
//	  schema:
//	    $ref: "#/definitions/ApplicationGroupParams"
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/ApplicationGroup"
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: Not Found
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *GroupAPI) UpdateGroup(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		group := a.requireOwnedGroup(ctx, id)
		if group == nil {
			return
		}
		params := model.ApplicationGroupParams{}
		if err := ctx.Bind(&params); err != nil {
			return
		}
		name := strings.TrimSpace(params.Name)
		if name == "" {
			ctx.AbortWithError(400, errors.New("group name must not be empty"))
			return
		}
		group.Name = name
		if err := a.DB.UpdateApplicationGroup(group); err != nil {
			handleGroupError(ctx, err)
			return
		}
		appIDs, err := a.DB.GetApplicationIDsByGroup(id)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		group.AppIDs = appIDs
		group.AppCount = len(appIDs)
		ctx.JSON(200, group)
	})
}

// DeleteGroup deletes an application group and its associations.
// swagger:operation DELETE /group/{id} group deleteGroup
//
// Delete an application group. The group's applications and messages are not
// deleted; only the group and its associations are removed.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the group id
//	  required: true
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: Not Found
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *GroupAPI) DeleteGroup(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		if a.requireOwnedGroup(ctx, id) == nil {
			return
		}
		successOrAbort(ctx, 500, a.DB.DeleteApplicationGroupByID(id))
	})
}

// AddApplicationToGroup associates an application with a group.
// swagger:operation PUT /group/{id}/application/{appId} group addApplicationToGroup
//
// Associate an application with a group. The application must belong to the
// authenticated user. The association is idempotent.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the group id
//	  required: true
//	  type: integer
//	  format: int64
//	- name: appId
//	  in: path
//	  description: the application id
//	  required: true
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/ApplicationGroup"
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: Not Found
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *GroupAPI) AddApplicationToGroup(ctx *gin.Context) {
	withID(ctx, "id", func(groupID uint) {
		withID(ctx, "appId", func(appID uint) {
			group := a.requireOwnedGroup(ctx, groupID)
			if group == nil {
				return
			}
			if !a.requireOwnedApplication(ctx, appID) {
				return
			}
			if success := successOrAbort(ctx, 500, a.DB.AddApplicationToGroup(groupID, appID)); !success {
				return
			}
			a.writeGroupWithApps(ctx, groupID)
		})
	})
}

// RemoveApplicationFromGroup disassociates an application from a group.
// swagger:operation DELETE /group/{id}/application/{appId} group removeApplicationFromGroup
//
// Remove the association between an application and a group. Neither the
// application nor its messages are deleted.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the group id
//	  required: true
//	  type: integer
//	  format: int64
//	- name: appId
//	  in: path
//	  description: the application id
//	  required: true
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/ApplicationGroup"
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: Not Found
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *GroupAPI) RemoveApplicationFromGroup(ctx *gin.Context) {
	withID(ctx, "id", func(groupID uint) {
		withID(ctx, "appId", func(appID uint) {
			group := a.requireOwnedGroup(ctx, groupID)
			if group == nil {
				return
			}
			if !a.requireOwnedApplication(ctx, appID) {
				return
			}
			if success := successOrAbort(ctx, 500, a.DB.RemoveApplicationFromGroup(groupID, appID)); !success {
				return
			}
			a.writeGroupWithApps(ctx, groupID)
		})
	})
}

// requireOwnedGroup loads the group and aborts with 404 when it does not exist
// or belongs to another user. A foreign group id must never be usable.
func (a *GroupAPI) requireOwnedGroup(ctx *gin.Context, id uint) *model.ApplicationGroup {
	group, err := a.DB.GetApplicationGroupByID(id)
	if success := successOrAbort(ctx, 500, err); !success {
		return nil
	}
	if group == nil || group.UserID != auth.GetUserID(ctx) {
		ctx.AbortWithError(404, errors.New("group does not exist"))
		return nil
	}
	return group
}

// requireOwnedApplication loads the application and aborts with 404 when it
// does not exist or belongs to another user. Returns true when owned.
func (a *GroupAPI) requireOwnedApplication(ctx *gin.Context, id uint) bool {
	app, err := a.DB.GetApplicationByID(id)
	if success := successOrAbort(ctx, 500, err); !success {
		return false
	}
	if app == nil || app.UserID != auth.GetUserID(ctx) {
		ctx.AbortWithError(404, fmt.Errorf("application with id %d doesn't exists", id))
		return false
	}
	return true
}

func (a *GroupAPI) writeGroupWithApps(ctx *gin.Context, groupID uint) {
	group, err := a.DB.GetApplicationGroupByID(groupID)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	appIDs, err := a.DB.GetApplicationIDsByGroup(groupID)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	group.AppIDs = appIDs
	group.AppCount = len(appIDs)
	ctx.JSON(200, group)
}

func handleGroupError(ctx *gin.Context, err error) {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		ctx.AbortWithError(400, errors.New("group name already exists"))
	} else {
		ctx.AbortWithError(500, err)
	}
}
