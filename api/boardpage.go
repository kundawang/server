package api

import (
	_ "embed"
	"net/http"

	"github.com/gin-gonic/gin"
)

// publicBoardPageHTML is the self-contained, dependency-free duty-room board
// page. It is served at the capability URL /board/<token> and talks only to
// the matching /board/<token>/info|messages|stream endpoints on the same origin.
//
//go:embed publicboard.html
var publicBoardPageHTML string

// boardUnavailableHTML is shown (with HTTP 404) when a visitor opens a board
// address whose token is unknown, rotated away or revoked.
const boardUnavailableHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex,nofollow">
<title>看板不可用 · Gotify</title>
<style>
  body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;
    background:#0b1020;color:#e8edff;font-family:"PingFang SC","Microsoft YaHei",system-ui,sans-serif;}
  .card{max-width:560px;margin:24px;padding:40px 36px;border:1px solid #263056;border-radius:18px;
    background:#141b31;text-align:center;}
  .icon{font-size:52px;margin-bottom:16px;}
  h1{margin:0 0 12px;font-size:24px;}
  p{margin:0;color:#9aa7d0;line-height:1.7;font-size:15px;}
</style>
</head>
<body>
  <div class="card">
    <div class="icon">🚫</div>
    <h1>公开看板不可用</h1>
    <p>该看板地址不存在，或已被应用所有者撤销 / 轮换。<br>旧链接不会再展示任何消息，请向应用所有者索取最新发布的只读看板地址。</p>
  </div>
</body>
</html>`

// serveBoardPage writes the board HTML with no-store caching. The global
// router middleware pre-sets Content-Type to application/json, so the HTML
// content type must be set explicitly before writing.
func serveBoardPage(ctx *gin.Context, html string, status int) {
	ctx.Header("Cache-Control", "no-store")
	ctx.Header("Pragma", "no-cache")
	ctx.Header("Content-Type", "text/html; charset=utf-8")
	ctx.Data(status, "text/html; charset=utf-8", []byte(html))
}

// BoardPage serves the anonymous read-only board screen for a valid board token.
// swagger:operation GET /board/{token} publicBoard getBoardPage
//
// Serves the standalone public board page. The token is the board capability
// issued by the application owner; no authentication is required.
//
//	---
//	produces: [text/html]
//	parameters:
//	- name: token
//	  in: path
//	  description: the public board capability token
//	  required: true
//	  type: string
//	responses:
//	  200:
//	    description: Ok
//	  404:
//	    description: Board unknown, rotated or revoked
func (a *PublicBoardAPI) BoardPage(ctx *gin.Context) {
	board, app, err := a.lookupBoard(ctx)
	if success := successOrAbort(ctx, http.StatusInternalServerError, err); !success {
		return
	}
	if board == nil || app == nil {
		serveBoardPage(ctx, boardUnavailableHTML, http.StatusNotFound)
		return
	}
	serveBoardPage(ctx, publicBoardPageHTML, http.StatusOK)
}
