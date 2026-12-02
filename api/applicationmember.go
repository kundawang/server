package api

import (
	"errors"
	"fmt"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetApplicationMembers returns all members of an application. Only the
// application owner can manage members.
// swagger:operation GET /application/{id}/member application getAppMembers
//
// Return all members of an application.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the application id
//	  required: true
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      type: array
//	      items:
//	        $ref: "#/definitions/ApplicationMember"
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
//	  500:
//	    description: Server Error
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *ApplicationAPI) GetApplicationMembers(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		if _, ok := a.ownerApplication(ctx, id); !ok {
			return
		}
		members, err := a.DB.GetApplicationMembers(id)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		ctx.JSON(200, members)
	})
}

// AddApplicationMember adds a member to an application. Only the application
// owner can add members; members themselves cannot re-delegate access. Adding
// an already existing membership is idempotent.
// swagger:operation POST /application/{id}/member application addAppMember
//
// Add a member to an application.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the application id
//	  required: true
//	  type: integer
//	  format: int64
//	- name: body
//	  in: body
//	  description: the user to add as a member
//	  required: true
//	  schema:
//	    $ref: "#/definitions/ApplicationMember"
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/ApplicationMember"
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
//	  500:
//	    description: Server Error
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *ApplicationAPI) AddApplicationMember(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		if _, ok := a.ownerApplication(ctx, id); !ok {
			return
		}

		params := model.ApplicationMember{}
		if err := ctx.Bind(&params); err != nil {
			return
		}

		if params.UserID == auth.GetUserID(ctx) {
			ctx.AbortWithError(400, errors.New("the application owner is already a member of the application"))
			return
		}

		user, err := a.DB.GetUserByID(params.UserID)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		if user == nil {
			ctx.AbortWithError(404, fmt.Errorf("user with id %d doesn't exist", params.UserID))
			return
		}

		existing, err := a.DB.GetApplicationMember(id, params.UserID)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		if existing != nil {
			existing.UserName = user.Name
			ctx.JSON(200, existing)
			return
		}

		member := &model.ApplicationMember{ApplicationID: id, UserID: params.UserID}
		if err := a.DB.CreateApplicationMember(member); err != nil {
			handleMemberError(ctx, err)
			return
		}
		member.UserName = user.Name
		ctx.JSON(200, member)
	})
}

// DeleteApplicationMember removes a member from an application. Only the
// application owner can remove members. After removal the member loses access
// on the next history query and stops receiving stream messages.
// swagger:operation DELETE /application/{id}/member/{userId} application deleteAppMember
//
// Remove a member from an application.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the application id
//	  required: true
//	  type: integer
//	  format: int64
//	- name: userId
//	  in: path
//	  description: the id of the user to remove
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
//	  500:
//	    description: Server Error
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *ApplicationAPI) DeleteApplicationMember(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		if _, ok := a.ownerApplication(ctx, id); !ok {
			return
		}
		withID(ctx, "userId", func(userID uint) {
			existing, err := a.DB.GetApplicationMember(id, userID)
			if success := successOrAbort(ctx, 500, err); !success {
				return
			}
			if existing == nil {
				ctx.AbortWithError(404, fmt.Errorf("user with id %d is not a member of application %d", userID, id))
				return
			}
			successOrAbort(ctx, 500, a.DB.DeleteApplicationMember(id, userID))
		})
	})
}

// ownerApplication loads the application and verifies that the current user is
// its owner. Members and other users get a 404 and cannot probe for the
// application's existence.
func (a *ApplicationAPI) ownerApplication(ctx *gin.Context, id uint) (*model.Application, bool) {
	app, err := a.DB.GetApplicationByID(id)
	if success := successOrAbort(ctx, 500, err); !success {
		return nil, false
	}
	if app == nil || app.UserID != auth.GetUserID(ctx) {
		ctx.AbortWithError(404, fmt.Errorf("app with id %d doesn't exists", id))
		return nil, false
	}
	return app, true
}

func handleMemberError(ctx *gin.Context, err error) {
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		ctx.AbortWithError(400, errors.New("user is already a member of the application"))
	} else {
		ctx.AbortWithError(500, err)
	}
}
