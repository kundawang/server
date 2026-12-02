# Public read-only boards

The duty-room screen needs to display a set of public alerts anonymously,
without giving the screen operator the application's full client/app token.
Gotify therefore lets an **application owner** explicitly publish a
**read-only public board** for one application. The board is addressed by an
unguessable capability token embedded in the URL; anonymous visitors can read
only that application's messages, and nothing else in the Gotify instance.

## Security model

- **Default private.** A freshly created application has no board
  (`GET /application/{id}/board` reports `published: false`). No public route
  exists for it until the owner calls publish.
- **Capability URL.** Publishing creates a random `pb_…` token
  (`crypto/rand`, ~239 bits) stored in the `public_boards` table with a unique
  index. The token is the only credential the public endpoints accept; no
  `X-Gotify-Key`, cookie or basic auth is used or required.
- **Single-application scope.** Every board request resolves the token to
  exactly one application and only ever returns that application's data.
  Other applications, users, user settings, clients and tokens are never
  queried or serialized.
- **Sanitized payloads.** Public history and WebSocket frames use
  `model.PublicMessage` (`id, appid, title, message, priority, date`).
  `extras` are always dropped at the conversion boundary — they may contain
  tokens, internal identifiers or other sensitive machine data.
- **The board token is not a Gotify token.** Presenting it as
  `X-Gotify-Key` to management or message endpoints is rejected (it is not an
  application or client token).
- **Owner-only management.** Publish / inspect / rotate / revoke are under
  the authenticated client group (`RequireClient`) and additionally check
  `application.UserID == authenticated user`; other users receive 404, same as
  the existing application endpoints.
- **Immediate invalidation.** Rotation replaces the token and revocation
  deletes the board row; both call the stream hub to close **all** live board
  WebSocket connections of the application. Old URLs then resolve to 404 for
  HTML, JSON and new WebSocket handshakes. Deleting the application also
  removes its board and closes its streams.
- **No caching.** All `/board/{token}…` responses send
  `Cache-Control: no-store` (and `Pragma: no-cache`), so browsers and shared
  caches cannot serve stale board data after rotation/revocation.
- **Log hygiene.** Access logs mask the token segment of `/board/<token>/…`.

## Endpoints

Anonymous (no authentication):

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/board/{token}` | Self-contained duty-room board page (HTML, offline-ready, safe Markdown rendering, auto-reconnect). |
| `GET` | `/board/{token}/info` | Board metadata: `name`, `description`, `image`. |
| `GET` | `/board/{token}/messages?limit=&since=` | Paged public history, newest first (same paging shape as `/message`, sanitized items). |
| `GET` | `/board/{token}/stream` | WebSocket streaming new sanitized `PublicMessage` frames; closed by the server on rotation/revocation/app deletion. |

Owner (client token, session cookie or basic auth, must own the application):

| Method | Path | Description |
| --- | --- | --- |
| `GET` | `/application/{id}/board` | Current status: `{published, token?, url?, messagesUrl?, streamUrl?}`. |
| `POST` | `/application/{id}/board/publish` | Publish the board (idempotent; returns the address). |
| `POST` | `/application/{id}/board/rotate` | Issue a new token; old link and streams die immediately; returns the new address. |
| `DELETE` | `/application/{id}/board` | Revoke the board; old link and streams die immediately. |

The web UI exposes these actions from the Applications table (megaphone icon →
**Public board** dialog), including copy/open address, rotate and revoke with
confirmation.

## Lifecycle example

```bash
# Owner authenticates with an admin client token or basic auth.
curl -u admin:admin -X POST http://gotify.example/application \
  -H 'Content-Type: application/json' -d '{"name":"Duty Room Alerts"}'
# -> {"id":1,"token":"gtfya....", ...}   (the app token stays with the integrator)

# Publish the public board; the returned url is the screen address.
curl -u admin:admin -X POST http://gotify.example/application/1/board/publish -d '{}'
# -> {"published":true,"token":"pb_…","url":"/board/pb_…",
#     "messagesUrl":"/board/pb_…/messages","streamUrl":"/board/pb_…/stream"}

# Anonymous visitor (no credentials):
curl http://gotify.example/board/pb_…/messages
curl -i -N -H 'Connection: Upgrade' -H 'Upgrade: websocket' \
  -H 'Sec-WebSocket-Key: …' -H 'Sec-WebSocket-Version: 13' \
  http://gotify.example/board/pb_…/stream

# Rotate or revoke -> old URL 404s and existing WS connections are closed.
curl -u admin:admin -X POST http://gotify.example/application/1/board/rotate -d '{}'
curl -u admin:admin -X DELETE http://gotify.example/application/1/board
```

## Verification

- Go integration suite: `go test ./router/ -run TestPublicBoard -v`
  (two applications, anonymous HTTP + real WebSockets, permission matrix,
  cache headers, pre/post-rotation connections, revocation, re-publication;
  race-clean under `go test -race`).
- Database tests: `go test ./database/ -run TestPublicBoard -v`.
- Black-box end-to-end against the compiled binary (builds the server, boots
  it on a random port with a fresh SQLite DB, drives HTTP and a stdlib
  WebSocket client):

```bash
bash scripts/verify_public_board.sh
# -> Verification summary: 66 checks, 0 failure(s); exit code 0
```

The script implements exactly the acceptance scenario: two applications, an
anonymous visitor, and connections before and after rotation, asserting
messages, permissions, caching headers and immediate invalidation.
