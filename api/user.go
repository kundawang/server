package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/auth/password"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/registration"
	"gorm.io/gorm"
)

// The UserDatabase interface for encapsulating database access.
type UserDatabase interface {
	GetUsers() ([]*model.User, error)
	GetUserByID(id uint) (*model.User, error)
	GetUserByName(name string) (*model.User, error)
	DeleteUserByID(id uint) error
	UpdateUser(user *model.User) error
	CreateUser(user *model.User) error
	CountUser(condition ...any) (int64, error)
}

// UserChangeNotifier notifies listeners for user changes.
type UserChangeNotifier struct {
	userDeletedCallbacks []func(uid uint) error
	userAddedCallbacks   []func(uid uint) error
}

// OnUserDeleted is called on user deletion.
func (c *UserChangeNotifier) OnUserDeleted(cb func(uid uint) error) {
	c.userDeletedCallbacks = append(c.userDeletedCallbacks, cb)
}

// OnUserAdded is called on user creation.
func (c *UserChangeNotifier) OnUserAdded(cb func(uid uint) error) {
	c.userAddedCallbacks = append(c.userAddedCallbacks, cb)
}

func (c *UserChangeNotifier) fireUserDeleted(uid uint) error {
	for _, cb := range c.userDeletedCallbacks {
		if err := cb(uid); err != nil {
			return err
		}
	}
	return nil
}

func (c *UserChangeNotifier) fireUserAdded(uid uint) error {
	for _, cb := range c.userAddedCallbacks {
		if err := cb(uid); err != nil {
			return err
		}
	}
	return nil
}

// The UserAPI provides handlers for managing users.
type UserAPI struct {
	DB                 UserDatabase
	PasswordStrength   int
	UserChangeNotifier *UserChangeNotifier
	Registration       bool
	// RegistrationAllowlist optionally restricts anonymous registration to
	// the administrator-maintained pre-approved usernames. A nil or empty
	// allowlist leaves registration open (when Registration is enabled).
	// It is only consulted for unauthenticated registration requests;
	// authenticated admin creation and OIDC registration bypass it.
	RegistrationAllowlist *registration.Allowlist
}

// GetUsers returns all the users
// swagger:operation GET /user user getUsers
//
// Return all users.
//
// Requires elevated authentication.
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
//	        $ref: "#/definitions/User"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *UserAPI) GetUsers(ctx *gin.Context) {
	users, err := a.DB.GetUsers()
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	var resp []*model.UserExternal
	for _, user := range users {
		resp = append(resp, toExternalUser(user))
	}

	ctx.JSON(200, resp)
}

// GetCurrentUser returns the current user
// swagger:operation GET /current/user user currentUser
//
// Return the current user.
//
// Requires elevated authentication.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/User"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *UserAPI) GetCurrentUser(ctx *gin.Context) {
	user, err := a.DB.GetUserByID(auth.GetUserID(ctx))
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	result := &model.CurrentUserExternal{
		ID:        user.ID,
		Name:      user.Name,
		Admin:     user.Admin,
		CreatedAt: user.CreatedAt,
	}
	client := auth.GetClient(ctx)
	if client != nil {
		result.ClientID = client.ID
		if client.ElevatedUntil != nil && time.Now().Before(*client.ElevatedUntil) {
			result.ElevatedUntil = client.ElevatedUntil
		}
	}
	ctx.JSON(200, result)
}

// CreateUser create a user.
// swagger:operation POST /user user createUser
//
// Create a user.
//
// With enabled registration: non admin users can be created without authentication.
// When an administrator-maintained registration allowlist is configured, anonymous
// registration is limited to names matching an allowlist entry after case and
// Unicode normalization; each allowlisted name can be created once.
// With disabled registrations: users can only be created by admin users with an elevated session.
//
// Requires elevated authentication.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: body
//	  in: body
//	  description: the user to add
//	  required: true
//	  schema:
//	    $ref: "#/definitions/CreateUserExternal"
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/User"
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
func (a *UserAPI) CreateUser(ctx *gin.Context) {
	user := model.CreateUserExternal{}
	// Bind aborts the request with 400 for malformed bodies or validation
	// errors, so a bind failure only needs to stop handling.
	if err := ctx.Bind(&user); err != nil {
		return
	}
	if err := password.ValidateNewPassword(user.Pass); err != nil {
		ctx.AbortWithError(http.StatusBadRequest, err)
		return
	}
	pw, err := password.CreatePassword(user.Pass, a.PasswordStrength)
	if err != nil {
		ctx.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to prepare password: %s", err))
		return
	}
	internal := &model.User{
		Name:  user.Name,
		Admin: user.Admin,
		Pass:  pw,
	}

	// The auth middleware guarantees authenticated requests to be elevated admins.
	// Only unauthenticated requests are limited to the registration checks.
	anonymous := auth.TryGetUserID(ctx) == nil
	if anonymous {
		if !a.Registration {
			ctx.AbortWithError(http.StatusUnauthorized, errors.New("you are not allowed to access this api"))
			return
		}
		if internal.Admin {
			ctx.AbortWithError(http.StatusUnauthorized, errors.New("you are not allowed to create an admin user"))
			return
		}
	}

	// The allowlist only gates anonymous registration. Authenticated admin
	// creation follows the regular user creation policy and never touches the
	// allowlist slots.
	var lease *registration.Lease
	if anonymous && a.RegistrationAllowlist != nil && a.RegistrationAllowlist.Len() > 0 {
		lease, err = a.RegistrationAllowlist.Acquire(internal.Name)
		if err != nil {
			switch {
			case errors.Is(err, registration.ErrNotApproved):
				// Generic message: never reveal the configured allowlist.
				ctx.AbortWithError(http.StatusForbidden, errors.New("registration is restricted to pre-approved usernames"))
			case errors.Is(err, registration.ErrSlotUnavailable):
				ctx.AbortWithError(http.StatusBadRequest, errors.New("username already exists"))
			default:
				ctx.AbortWithError(http.StatusInternalServerError, err)
			}
			return
		}
		// Released automatically on every path that does not commit the slot.
		defer lease.Release()
	}

	existingUser, err := a.DB.GetUserByName(internal.Name)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}

	if existingUser != nil {
		ctx.AbortWithError(400, errors.New("username already exists"))
		return
	}

	// Allowlist matching is canonical (case and Unicode normalization), so a
	// case/normalization variant of an account that already exists must not
	// slip past the exact-name lookup when the database collation treats the
	// raw names as distinct.
	if lease != nil {
		canonicalExists, err := a.canonicalUsernameExists(internal.Name)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		if canonicalExists {
			ctx.AbortWithError(400, errors.New("username already exists"))
			return
		}
	}

	if err := a.DB.CreateUser(internal); err != nil {
		// The unique index on users.name is the durable backstop for races
		// (for example an admin creating the same name concurrently).
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			ctx.AbortWithError(400, errors.New("username already exists"))
			return
		}
		ctx.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	// The allowlist quota is consumed only after the account was created.
	if lease != nil {
		lease.Commit()
	}
	if err := a.UserChangeNotifier.fireUserAdded(internal.ID); err != nil {
		ctx.AbortWithError(500, err)
		return
	}
	ctx.JSON(200, toExternalUser(internal))
}

// canonicalUsernameExists reports whether any stored user name canonicalizes to
// the same key as name. It is used for allowlist registration so that
// case/Unicode variants of existing accounts are rejected.
func (a *UserAPI) canonicalUsernameExists(name string) (bool, error) {
	users, err := a.DB.GetUsers()
	if err != nil {
		return false, err
	}
	key := registration.Canonical(name)
	for _, existing := range users {
		if registration.Canonical(existing.Name) == key {
			return true, nil
		}
	}
	return false, nil
}

// GetUserByID returns the user by id
// swagger:operation GET /user/{id} user getUser
//
// Get a user.
//
// Requires elevated authentication.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the user id
//	  required: true
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/User"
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
func (a *UserAPI) GetUserByID(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		user, err := a.DB.GetUserByID(id)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		if user != nil {
			ctx.JSON(200, toExternalUser(user))
		} else {
			ctx.AbortWithError(404, errors.New("user does not exist"))
		}
	})
}

// DeleteUserByID deletes the user by id
// swagger:operation DELETE /user/{id} user deleteUser
//
// Deletes a user.
//
// Requires elevated authentication.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the user id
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
func (a *UserAPI) DeleteUserByID(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		user, err := a.DB.GetUserByID(id)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		if user != nil {
			adminCount, err := a.DB.CountUser(&model.User{Admin: true})
			if success := successOrAbort(ctx, 500, err); !success {
				return
			}
			if user.Admin && adminCount == 1 {
				ctx.AbortWithError(400, errors.New("cannot delete last admin"))
				return
			}
			if err := a.UserChangeNotifier.fireUserDeleted(id); err != nil {
				ctx.AbortWithError(500, err)
				return
			}
			successOrAbort(ctx, 500, a.DB.DeleteUserByID(id))
		} else {
			ctx.AbortWithError(404, errors.New("user does not exist"))
		}
	})
}

// ChangePassword changes the password from the current user
// swagger:operation POST /current/user/password user updateCurrentUser
//
// Update the password of the current user.
//
// Requires elevated authentication.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: body
//	  in: body
//	  description: the user
//	  required: true
//	  schema:
//	    $ref: "#/definitions/UserPass"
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
func (a *UserAPI) ChangePassword(ctx *gin.Context) {
	pw := model.UserExternalPass{}
	if err := ctx.Bind(&pw); err == nil {
		if err := password.ValidateNewPassword(pw.Pass); err != nil {
			ctx.AbortWithError(http.StatusBadRequest, err)
			return
		}
		user, err := a.DB.GetUserByID(auth.GetUserID(ctx))
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		pw, err := password.CreatePassword(pw.Pass, a.PasswordStrength)
		if err != nil {
			ctx.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to prepare password: %s", err))
			return
		}
		user.Pass = pw
		successOrAbort(ctx, 500, a.DB.UpdateUser(user))
	}
}

// UpdateUserByID updates and user by id
// swagger:operation POST /user/{id} user updateUser
//
// Update a user.
//
// Requires elevated authentication.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the user id
//	  required: true
//	  type: integer
//	  format: int64
//	- name: body
//	  in: body
//	  description: the updated user
//	  required: true
//	  schema:
//	    $ref: "#/definitions/UpdateUserExternal"
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/User"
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
func (a *UserAPI) UpdateUserByID(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		var updatedUser *model.UpdateUserExternal
		if err := ctx.Bind(&updatedUser); err == nil {
			dbUser, err := a.DB.GetUserByID(id)
			if success := successOrAbort(ctx, 500, err); !success {
				return
			}
			if dbUser != nil {
				adminCount, err := a.DB.CountUser(&model.User{Admin: true})
				if success := successOrAbort(ctx, 500, err); !success {
					return
				}
				if !updatedUser.Admin && dbUser.Admin && adminCount == 1 {
					ctx.AbortWithError(400, errors.New("cannot delete last admin"))
					return
				}

				dbUser.Name = updatedUser.Name
				dbUser.Admin = updatedUser.Admin

				if updatedUser.Pass != "" {
					if err := password.ValidateNewPassword(updatedUser.Pass); err != nil {
						ctx.AbortWithError(http.StatusBadRequest, err)
						return
					}
					pw, err := password.CreatePassword(updatedUser.Pass, a.PasswordStrength)
					if err != nil {
						ctx.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to prepare password: %s", err))
						return
					}
					dbUser.Pass = pw
				}
				if success := successOrAbort(ctx, 500, a.DB.UpdateUser(dbUser)); !success {
					return
				}
				ctx.JSON(200, toExternalUser(dbUser))
			} else {
				ctx.AbortWithError(404, errors.New("user does not exist"))
			}
		}
	})
}

func toExternalUser(internal *model.User) *model.UserExternal {
	return &model.UserExternal{
		Name:      internal.Name,
		Admin:     internal.Admin,
		ID:        internal.ID,
		CreatedAt: internal.CreatedAt,
	}
}
