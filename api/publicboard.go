package api

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
)

// PublicBoardDatabase is the database surface used by the public board APIs.
type PublicBoardDatabase interface {
	GetPublicBoardByToken(token string) (*model.PublicBoard, error)
	GetPublicBoardByApplicationID(applicationID uint) (*model.PublicBoard, error)
	CreatePublicBoard(board *model.PublicBoard) error
	UpdatePublicBoardToken(applicationID uint, token string) error
	DeletePublicBoardByApplicationID(applicationID uint) error
	GetApplicationByID(id uint) (*model.Application, error)
	GetMessagesByApplicationSince(appID uint, limit int, since uint) ([]*model.Message, error)
}

// BoardStreamNotifier is the streaming surface used by the board APIs.
type BoardStreamNotifier interface {
	HandleBoard(ctx *gin.Context, appID uint, token string)
	NotifyBoardMessage(appID uint, message *model.PublicMessage)
	CloseBoardConnections(appID uint)
}

// PublicBoardAPI serves the anonymous, read-only public board endpoints.
// Every route is addressed by an unguessable capability token; no Gotify
// token or session is accepted or required.
type PublicBoardAPI struct {
	DB      PublicBoardDatabase
	Streams BoardStreamNotifier
}

// BoardAdminAPI lets the owning application's authenticated owner publish,
// inspect, rotate and revoke the public board of one of their applications.
type BoardAdminAPI struct {
	DB      PublicBoardDatabase
	Streams BoardStreamNotifier
}

// lookupBoard resolves the token in the URL path to a published board and its
// application. A missing/unknown/rotated/revoked token yields (nil, nil, nil)
// so callers can respond with a uniform 404 without revealing whether the
// token ever existed. Infrastructure errors are returned separately.
func (a *PublicBoardAPI) lookupBoard(ctx *gin.Context) (*model.PublicBoard, *model.Application, error) {
	token := ctx.Param("token")
	if token == "" {
		return nil, nil, nil
	}
	board, err := a.DB.GetPublicBoardByToken(token)
	if err != nil {
		return nil, nil, err
	}
	if board == nil {
		return nil, nil, nil
	}
	app, err := a.DB.GetApplicationByID(board.ApplicationID)
	if err != nil {
		return nil, nil, err
	}
	if app == nil {
		return nil, nil, nil
	}
	return board, app, nil
}

func abortBoardNotFound(ctx *gin.Context) {
	ctx.AbortWithError(http.StatusNotFound, errors.New("public board does not exist or has been revoked"))
}

// setNoStore marks a response as non-cacheable by browsers and shared caches.
// Public board data must never be served from a stale cache after rotation or
// revocation, and anonymous responses must not be persisted by intermediaries.
func setNoStore(ctx *gin.Context) {
	ctx.Header("Cache-Control", "no-store")
	ctx.Header("Pragma", "no-cache")
}

// publicImageURL returns the unauthenticated image URL for an application,
// mirroring ApplicationAPI.sanitizeApplication but without mutating the model.
func publicImageURL(app *model.Application) string {
	if app.Image == "" {
		return "/static/defaultapp.png"
	}
	return "/image/" + app.Image
}

func toPublicMessage(msg *model.Message) *model.PublicMessage {
	return &model.PublicMessage{
		ID:            msg.ID,
		ApplicationID: msg.ApplicationID,
		Title:         msg.Title,
		Message:       msg.Message,
		Priority:      msg.Priority,
		Date:          msg.Date,
	}
}

func buildPublicPaging(ctx *gin.Context, paging *pagingParams, messages []*model.Message) *model.PublicPagedMessages {
	next := ""
	since := uint(0)
	useMessages := messages
	if len(messages) > paging.Limit {
		useMessages = messages[:len(messages)-1]
		since = useMessages[len(useMessages)-1].ID
		query := url.Values{}
		query.Add("limit", strconv.Itoa(paging.Limit))
		query.Add("since", strconv.FormatUint(uint64(since), 10))
		next = ctx.Request.URL.Path + "?" + query.Encode()
	}
	publicMessages := make([]*model.PublicMessage, 0, len(useMessages))
	for _, msg := range useMessages {
		publicMessages = append(publicMessages, toPublicMessage(msg))
	}
	return &model.PublicPagedMessages{
		Paging:   model.Paging{Size: len(publicMessages), Limit: paging.Limit, Next: next, Since: since},
		Messages: publicMessages,
	}
}

// BoardInfo returns the display-safe metadata of a public board.
// swagger:operation GET /board/{token}/info publicBoard getBoardInfo
//
// Return the public board metadata (application name, description and image).
// No authentication is required; the board token is the capability.
//
//	---
//	produces: [application/json]
//	parameters:
//	- name: token
//	  in: path
//	  description: the public board capability token
//	  required: true
//	  type: string
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      $ref: "#/definitions/PublicBoardInfo"
//	  404:
//	    description: Board unknown, rotated or revoked
//	    schema:
//	      $ref: "#/definitions/Error"
func (a *PublicBoardAPI) BoardInfo(ctx *gin.Context) {
	board, app, err := a.lookupBoard(ctx)
	if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
		return
	}
	if board == nil || app == nil {
		abortBoardNotFound(ctx)
		return
	}
	setNoStore(ctx)
	ctx.Header("Content-Type", "application/json; charset=utf-8")
	ctx.JSON(http.StatusOK, &model.PublicBoardInfo{
		Name:        app.Name,
		Description: app.Description,
		Image:       publicImageURL(app),
	})
}

// BoardMessages returns the sanitized public history of a board.
// swagger:operation GET /board/{token}/messages publicBoard getBoardMessages
//
// Return the public message history of one board. Only messages of the board's
// application are returned; extras and all other applications' data are never
// included. Paging works like /message (limit/since, newest first).
//
//	---
//	produces: [application/json]
//	parameters:
//	- name: token
//	  in: path
//	  description: the public board capability token
//	  required: true
//	  type: string
//	- name: limit
//	  in: query
//	  description: the maximal amount of messages to return
//	  required: false
//	  maximum: 200
//	  minimum: 1
//	  default: 100
//	  type: integer
//	- name: since
//	  in: query
//	  description: return all messages with an ID less than this value
//	  minimum: 0
//	  required: false
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      $ref: "#/definitions/PublicPagedMessages"
//	  400:
//	    description: Bad Request
//	    schema:
//	      $ref: "#/definitions/Error"
//	  404:
//	    description: Board unknown, rotated or revoked
//	    schema:
//	      $ref: "#/definitions/Error"
func (a *PublicBoardAPI) BoardMessages(ctx *gin.Context) {
	board, app, err := a.lookupBoard(ctx)
	if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
		return
	}
	if board == nil || app == nil {
		abortBoardNotFound(ctx)
		return
	}
	setNoStore(ctx)
	withPaging(ctx, func(params *pagingParams) {
		// The +1 is used to detect a further page and removed by buildPublicPaging.
		messages, err := a.DB.GetMessagesByApplicationSince(app.ID, params.Limit+1, params.Since)
		if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
			return
		}
		ctx.Header("Content-Type", "application/json; charset=utf-8")
		ctx.JSON(http.StatusOK, buildPublicPaging(ctx, params, messages))
	})
}

// BoardStream upgrades to a WebSocket that streams new public messages.
// swagger:operation GET /board/{token}/stream publicBoard streamBoard
//
// WebSocket returning newly created public messages of the board's application.
// The connection is closed immediately by the server when the owner rotates or
// revokes the board address (or deletes the application).
//
//	---
//	schema: ws, wss
//	produces: [application/json]
//	parameters:
//	- name: token
//	  in: path
//	  description: the public board capability token
//	  required: true
//	  type: string
//	responses:
//	  101:
//	    description: Switching Protocols
//	  404:
//	    description: Board unknown, rotated or revoked
//	    schema:
//	      $ref: "#/definitions/Error"
func (a *PublicBoardAPI) BoardStream(ctx *gin.Context) {
	board, app, err := a.lookupBoard(ctx)
	if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
		return
	}
	if board == nil || app == nil {
		abortBoardNotFound(ctx)
		return
	}
	setNoStore(ctx)
	a.Streams.HandleBoard(ctx, app.ID, board.Token)
}

// boardStatus builds the owner-facing status payload with ready-to-use paths.
func boardStatus(board *model.PublicBoard) *model.PublicBoardStatus {
	if board == nil || board.Token == "" {
		return &model.PublicBoardStatus{Published: false}
	}
	return &model.PublicBoardStatus{
		Published:   true,
		Token:       board.Token,
		URL:         "/board/" + board.Token,
		MessagesURL: "/board/" + board.Token + "/messages",
		StreamURL:   "/board/" + board.Token + "/stream",
	}
}

// loadOwnedApp loads an application and verifies the authenticated principal
// owns it. On failure it aborts with the same 404 as the other application
// endpoints so existence is not disclosed to other users.
func (a *BoardAdminAPI) loadOwnedApp(ctx *gin.Context, id uint) (*model.Application, bool) {
	app, err := a.DB.GetApplicationByID(id)
	if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
		return nil, false
	}
	if app == nil || app.UserID != auth.GetUserID(ctx) {
		ctx.AbortWithError(http.StatusNotFound, errors.New("application does not exist"))
		return nil, false
	}
	return app, true
}

// GetBoard returns the current public board configuration of an application.
// swagger:operation GET /application/{id}/board application getApplicationBoard
//
// Return the public board status (including the capability token and address)
// for an application owned by the authenticated user.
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
//	      $ref: "#/definitions/PublicBoardStatus"
//	  401:
//	    description: Unauthorized
//	    schema:
//	      $ref: "#/definitions/Error"
//	  404:
//	    description: Application does not exist or is not owned by the caller
//	    schema:
//	      $ref: "#/definitions/Error"
func (a *BoardAdminAPI) GetBoard(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		if _, ok := a.loadOwnedApp(ctx, id); !ok {
			return
		}
		board, err := a.DB.GetPublicBoardByApplicationID(id)
		if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
			return
		}
		ctx.JSON(http.StatusOK, boardStatus(board))
	})
}

// PublishBoard explicitly publishes the read-only public board of an app.
// It is idempotent: publishing an already published board returns the existing
// address without rotating the token.
// swagger:operation POST /application/{id}/board/publish application publishApplicationBoard
//
// Publish a read-only anonymous public board for the application. The response
// contains the board capability token and the address to display on the duty
// room screen. All applications are private until this action is taken.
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
//	      $ref: "#/definitions/PublicBoardStatus"
//	  401:
//	    description: Unauthorized
//	    schema:
//	      $ref: "#/definitions/Error"
//	  404:
//	    description: Application does not exist or is not owned by the caller
//	    schema:
//	      $ref: "#/definitions/Error"
func (a *BoardAdminAPI) PublishBoard(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		if _, ok := a.loadOwnedApp(ctx, id); !ok {
			return
		}
		board, err := a.DB.GetPublicBoardByApplicationID(id)
		if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
			return
		}
		if board != nil {
			ctx.JSON(http.StatusOK, boardStatus(board))
			return
		}
		board = &model.PublicBoard{
			ApplicationID: id,
			Token:         auth.GeneratePublicBoardToken(),
		}
		if success := successOrAbort(ctx, http.StatusInternalServerError, a.DB.CreatePublicBoard(board)); !success {
			return
		}
		ctx.JSON(http.StatusOK, boardStatus(board))
	})
}

// RotateBoard issues a new board capability token and immediately closes all
// existing board streams of the application. The old address stops working at
// once; the response carries the new address.
// swagger:operation POST /application/{id}/board/rotate application rotateApplicationBoard
//
// Rotate the public board address. The previous link and every connected
// real-time stream using it are invalidated immediately.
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
//	      $ref: "#/definitions/PublicBoardStatus"
//	  401:
//	    description: Unauthorized
//	    schema:
//	      $ref: "#/definitions/Error"
//	  404:
//	    description: Application does not exist or is not owned by the caller
//	    schema:
//	      $ref: "#/definitions/Error"
func (a *BoardAdminAPI) RotateBoard(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		if _, ok := a.loadOwnedApp(ctx, id); !ok {
			return
		}
		board, err := a.DB.GetPublicBoardByApplicationID(id)
		if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
			return
		}
		newToken := auth.GeneratePublicBoardToken()
		if board == nil {
			board = &model.PublicBoard{ApplicationID: id, Token: newToken}
			if success := successOrAbort(ctx, http.StatusInternalServerError, a.DB.CreatePublicBoard(board)); !success {
				return
			}
		} else {
			if success := successOrAbort(ctx, http.StatusInternalServerError, a.DB.UpdatePublicBoardToken(id, newToken)); !success {
				return
			}
			board.Token = newToken
		}
		// Invalidate every live stream of this board before responding so the
		// old address cannot keep receiving messages.
		if a.Streams != nil {
			a.Streams.CloseBoardConnections(id)
		}
		ctx.JSON(http.StatusOK, boardStatus(board))
	})
}

// RevokeBoard deletes the board and closes all its live streams. Afterwards the
// old address resolves to 404 for both history and WebSocket connections.
// swagger:operation DELETE /application/{id}/board application revokeApplicationBoard
//
// Revoke the public board. The old link and all connected real-time streams
// stop working immediately; the application becomes private again.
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
//	      $ref: "#/definitions/PublicBoardStatus"
//	  401:
//	    description: Unauthorized
//	    schema:
//	      $ref: "#/definitions/Error"
//	  404:
//	    description: Application does not exist or is not owned by the caller
//	    schema:
//	      $ref: "#/definitions/Error"
func (a *BoardAdminAPI) RevokeBoard(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		if _, ok := a.loadOwnedApp(ctx, id); !ok {
			return
		}
		if success := successOrAbort(ctx, http.StatusInternalServerError, a.DB.DeletePublicBoardByApplicationID(id)); !success {
			return
		}
		if a.Streams != nil {
			a.Streams.CloseBoardConnections(id)
		}
		ctx.JSON(http.StatusOK, &model.PublicBoardStatus{Published: false})
	})
}
