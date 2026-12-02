package api

import (
	"errors"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
)

// GetMessageReads returns the authenticated user's persistent read-state
// change feed. With `since=0` (default) it returns the current read states
// (newest page follows cursor ascending). With `since=<cursor>` it returns
// only changes with a cursor greater than the given value, which is how a
// client catches up after a reconnect.
//
// swagger:operation GET /message/read message getMessageReads
//
// Return the per-user message read-state change feed.
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: limit
//	  in: query
//	  description: the maximal amount of read-state changes to return
//	  required: false
//	  maximum: 200
//	  minimum: 1
//	  default: 100
//	  type: integer
//	- name: since
//	  in: query
//	  description: return read-state changes with a cursor greater than this value
//	  minimum: 0
//	  required: false
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/PagedMessageReads"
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
func (a *MessageAPI) GetMessageReads(ctx *gin.Context) {
	userID := auth.GetUserID(ctx)
	withPaging(ctx, func(params *pagingParams) {
		// the +1 is used to check if there are more changes and is removed in buildReadPaging.
		states, err := a.DB.GetMessageReadChangesSince(userID, params.Since, params.Limit+1)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		ctx.JSON(200, buildReadPaging(ctx, params, states))
	})
}

// MarkMessagesRead marks one or more messages of the authenticated user as
// read. The operation is idempotent: marking an already-read message again
// succeeds, changes nothing and emits no duplicate realtime event. Every
// message id must belong to an application owned by the authenticated user;
// foreign or unknown ids result in 404 and no state is written.
//
// When at least one new read state is persisted, the change is broadcast over
// the existing WebSocket stream to all other (and the originating) connected
// clients of the same user as a `message_read` event.
//
// swagger:operation POST /message/read message markMessagesRead
//
// Mark messages as read (bulk, idempotent).
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: body
//	  in: body
//	  description: the message ids to mark read
//	  required: true
//	  schema:
//	    $ref: "#/definitions/MarkMessagesReadRequest"
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      $ref: "#/definitions/MarkMessagesReadResponse"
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
//	    description: Message does not exist or belongs to another user
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *MessageAPI) MarkMessagesRead(ctx *gin.Context) {
	var request model.MarkMessagesReadRequest
	// An empty body or a body without ids is rejected below; Bind aborts with
	// 400 on malformed JSON.
	if err := ctx.Bind(&request); err != nil {
		return
	}
	ids := normalizeReadIDs(request.IDs, request.MessageIDs, []uint{request.ID})
	a.markRead(ctx, auth.GetUserID(ctx), ids)
}

// MarkMessageRead marks a single message (path parameter) as read. It is the
// singular REST variant of MarkMessagesRead and shares all guarantees
// (idempotency, user scoping and realtime sync).
//
// swagger:operation POST /message/{id}/read message markMessageRead
//
// Mark a single message as read (idempotent).
//
//	---
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: id
//	  in: path
//	  description: the message id
//	  required: true
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      $ref: "#/definitions/MarkMessagesReadResponse"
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
//	    description: Message does not exist or belongs to another user
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *MessageAPI) MarkMessageRead(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		a.markRead(ctx, auth.GetUserID(ctx), []uint{id})
	})
}

// markRead validates ownership of all requested ids, persists the read state
// idempotently, broadcasts the new changes to the user's stream clients and
// returns the resulting states.
func (a *MessageAPI) markRead(ctx *gin.Context, userID uint, ids []uint) {
	ids = uniquePositiveIDs(ids)
	if len(ids) == 0 {
		ctx.AbortWithError(400, errors.New("at least one message id is required"))
		return
	}

	ownedIDs, err := a.DB.GetOwnedMessageIDs(userID, ids)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	// Do not distinguish "unknown id" from "owned by another user": both are
	// 404 so the existence of other users' messages is never disclosed.
	if len(uniquePositiveIDs(ownedIDs)) != len(ids) {
		ctx.AbortWithError(404, errors.New("message does not exist"))
		return
	}

	created, saved, err := a.DB.MarkMessagesRead(userID, ids, timeNow())
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}

	if a.ReadStateNotifier != nil && len(created) > 0 {
		changes := make([]model.MessageReadChange, 0, len(created))
		var cursor uint
		for _, state := range created {
			changes = append(changes, model.MessageReadChange{
				MessageID: state.MessageID,
				ReadAt:    state.ReadAt,
				Cursor:    state.ID,
			})
			if state.ID > cursor {
				cursor = state.ID
			}
		}
		a.ReadStateNotifier.NotifyMessageRead(userID, &model.MessageReadEvent{
			Event:   model.MessageReadEventName,
			UserID:  userID,
			Cursor:  cursor,
			Changes: changes,
		})
	}

	ctx.JSON(200, &model.MarkMessagesReadResponse{
		Reads:  toMessageReadExternals(saved),
		Cursor: maxReadCursor(saved),
	})
}

func buildReadPaging(ctx *gin.Context, params *pagingParams, states []*model.MessageReadState) *model.PagedMessageReads {
	next := ""
	since := uint(0)
	useStates := states
	if len(states) > params.Limit {
		useStates = states[:params.Limit]
		since = useStates[len(useStates)-1].ID
		query := url.Values{}
		query.Add("limit", strconv.Itoa(params.Limit))
		query.Add("since", strconv.FormatUint(uint64(since), 10))
		next = ctx.Request.URL.Path + "?" + query.Encode()
	}
	return &model.PagedMessageReads{
		Paging: model.Paging{
			Size:  len(useStates),
			Limit: params.Limit,
			Next:  next,
			Since: since,
		},
		Reads: toMessageReadExternals(useStates),
	}
}

func toMessageReadExternals(states []*model.MessageReadState) []*model.MessageReadExternal {
	result := make([]*model.MessageReadExternal, 0, len(states))
	for _, state := range states {
		result = append(result, toMessageReadExternal(state))
	}
	return result
}

func toMessageReadExternal(state *model.MessageReadState) *model.MessageReadExternal {
	return &model.MessageReadExternal{
		MessageID: state.MessageID,
		ReadAt:    state.ReadAt,
		Cursor:    state.ID,
	}
}

func maxReadCursor(states []*model.MessageReadState) uint {
	var max uint
	for _, state := range states {
		if state.ID > max {
			max = state.ID
		}
	}
	return max
}

func normalizeReadIDs(groups ...[]uint) []uint {
	var ids []uint
	for _, group := range groups {
		ids = append(ids, group...)
	}
	return uniquePositiveIDs(ids)
}

func uniquePositiveIDs(ids []uint) []uint {
	seen := make(map[uint]struct{}, len(ids))
	result := make([]uint, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
	}
	return result
}
