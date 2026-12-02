package stream

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/model"
)

// boardClient is a connected anonymous viewer of one public board. Unlike the
// authenticated user streams (keyed by user id), board streams are keyed by
// the stable application id so that rotating the board token can close every
// connection of the board at once.
type boardClient struct {
	conn    *websocket.Conn
	onClose func(*boardClient)
	write   chan *model.PublicMessage
	closed  chan struct{}
	appID   uint
	token   string
	once    once
}

func newBoardClient(conn *websocket.Conn, appID uint, token string, onClose func(*boardClient)) *boardClient {
	return &boardClient{
		conn:    conn,
		write:   make(chan *model.PublicMessage, 1),
		closed:  make(chan struct{}),
		appID:   appID,
		token:   token,
		onClose: onClose,
	}
}

// Close closes the underlying connection. It is safe to call multiple times.
func (c *boardClient) Close() {
	c.once.Do(func() {
		c.conn.Close()
		close(c.closed)
	})
}

// NotifyClose closes the connection and removes it from the registry.
func (c *boardClient) NotifyClose() {
	c.once.Do(func() {
		c.conn.Close()
		close(c.closed)
		c.onClose(c)
	})
}

func (c *boardClient) startReading(pongWait time.Duration) {
	defer c.NotifyClose()
	c.conn.SetReadLimit(64)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(appData string) error {
		c.conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})
	for {
		if _, _, err := c.conn.NextReader(); err != nil {
			printWebSocketError("BoardReadError", err)
			return
		}
	}
}

func (c *boardClient) startWriteHandler(pingPeriod time.Duration) {
	pingTicker := time.NewTicker(pingPeriod)
	defer func() {
		c.NotifyClose()
		pingTicker.Stop()
	}()

	for {
		select {
		case <-c.closed:
			return
		case message := <-c.write:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := writeJSON(c.conn, message); err != nil {
				printWebSocketError("BoardWriteError", err)
				return
			}
		case <-pingTicker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := ping(c.conn); err != nil {
				printWebSocketError("BoardPingError", err)
				return
			}
		}
	}
}

func (a *API) registerBoard(client *boardClient) {
	a.lock.Lock()
	defer a.lock.Unlock()
	a.boardClients[client.appID] = append(a.boardClients[client.appID], client)
}

func (a *API) removeBoard(remove *boardClient) {
	a.lock.Lock()
	defer a.lock.Unlock()
	if boardClients, ok := a.boardClients[remove.appID]; ok {
		for i, client := range boardClients {
			if client == remove {
				a.boardClients[remove.appID] = append(boardClients[:i], boardClients[i+1:]...)
				break
			}
		}
	}
}

// HandleBoard upgrades the request to a WebSocket and registers the connection
// as an anonymous viewer of the board belonging to appID. The caller is
// responsible for resolving the board capability token and verifying that it
// is currently valid before invoking this method.
func (a *API) HandleBoard(ctx *gin.Context, appID uint, token string) {
	conn, err := a.upgrader.Upgrade(ctx.Writer, ctx.Request, nil)
	if err != nil {
		ctx.Error(err)
		return
	}

	client := newBoardClient(conn, appID, token, a.removeBoard)
	a.registerBoard(client)
	go client.startReading(a.pongTimeout)
	go client.startWriteHandler(a.pingPeriod)
}

// NotifyBoardMessage delivers a sanitized public message to every connected
// viewer of the application's board.
func (a *API) NotifyBoardMessage(appID uint, msg *model.PublicMessage) {
	a.lock.RLock()
	defer a.lock.RUnlock()
	if boardClients, ok := a.boardClients[appID]; ok {
		for _, client := range boardClients {
			select {
			case client.write <- msg:
			case <-client.closed:
			}
		}
	}
}

// CloseBoardConnections immediately closes all live board streams of an
// application. It is invoked when the board is rotated or revoked (or the
// application is deleted), so connections opened with an old address die at
// once instead of continuing to receive messages.
func (a *API) CloseBoardConnections(appID uint) {
	a.lock.Lock()
	defer a.lock.Unlock()
	if boardClients, ok := a.boardClients[appID]; ok {
		for _, client := range boardClients {
			client.Close()
		}
		delete(a.boardClients, appID)
	}
}

// ConnectedBoardCount returns the number of live board connections for an app
// (used by tests and diagnostics).
func (a *API) ConnectedBoardCount(appID uint) int {
	a.lock.RLock()
	defer a.lock.RUnlock()
	return len(a.boardClients[appID])
}
