package api

import (
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	gerror "github.com/gotify/server/v3/error"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func qEscape(s string) string { return url.QueryEscape(s) }

func TestBuildExtrasFromPairs(t *testing.T) {
	encodedClickURL := "https://example.com/jump?id=42&ref=mail"

	cases := []struct {
		name    string
		pairs   []extrasPair
		want    map[string]any
		wantErr string
	}{
		{
			name: "direct dot path from gotify/server#185",
			pairs: []extrasPair{
				{Key: "client::display.contentType", Value: "text/markdown"},
			},
			want: map[string]any{
				"client::display": map[string]any{"contentType": "text/markdown"},
			},
		},
		{
			name: "encoded click link value is preserved verbatim after decoding",
			pairs: []extrasPair{
				{Key: "client::notification.click.url", Value: encodedClickURL},
			},
			want: map[string]any{
				"client::notification": map[string]any{
					"click": map[string]any{"url": encodedClickURL},
				},
			},
		},
		{
			name: "explicit bracket path with extras root",
			pairs: []extrasPair{
				{Key: "extras[client::notification][click][url]", Value: encodedClickURL},
				{Key: "extras[client::display][contentType]", Value: "text/markdown"},
			},
			want: map[string]any{
				"client::notification": map[string]any{
					"click": map[string]any{"url": encodedClickURL},
				},
				"client::display": map[string]any{"contentType": "text/markdown"},
			},
		},
		{
			name: "explicit dot path with extras root",
			pairs: []extrasPair{
				{Key: "extras.client::notification.click.url", Value: encodedClickURL},
			},
			want: map[string]any{
				"client::notification": map[string]any{
					"click": map[string]any{"url": encodedClickURL},
				},
			},
		},
		{
			name: "mixed dot and bracket separators",
			pairs: []extrasPair{
				{Key: "client::notification[click][url]", Value: encodedClickURL},
			},
			want: map[string]any{
				"client::notification": map[string]any{
					"click": map[string]any{"url": encodedClickURL},
				},
			},
		},
		{
			name: "sibling branches merge into nested document",
			pairs: []extrasPair{
				{Key: "client::notification.click.url", Value: "https://a.example"},
				{Key: "client::display.contentType", Value: "text/plain"},
				{Key: "home::lights::on.brightness", Value: "15"},
			},
			want: map[string]any{
				"client::notification": map[string]any{
					"click": map[string]any{"url": "https://a.example"},
				},
				"client::display":  map[string]any{"contentType": "text/plain"},
				"home::lights::on": map[string]any{"brightness": "15"},
			},
		},
		{
			name: "empty bracket appends array elements in order",
			pairs: []extrasPair{
				{Key: "extras[home::tags][colors][]", Value: "red"},
				{Key: "extras[home::tags][colors][]", Value: "green"},
				{Key: "extras[home::tags][colors][]", Value: "blue"},
			},
			want: map[string]any{
				"home::tags": map[string]any{"colors": []any{"red", "green", "blue"}},
			},
		},
		{
			name: "array can be the direct value of a namespace key",
			pairs: []extrasPair{
				{Key: "extras[home::tags][]", Value: "red"},
				{Key: "extras[home::tags][]", Value: "blue"},
			},
			want: map[string]any{
				"home::tags": []any{"red", "blue"},
			},
		},
		{
			name: "digit segments build indexed arrays even out of order",
			pairs: []extrasPair{
				{Key: "extras[home::items][list][1]", Value: "b"},
				{Key: "extras[home::items][list][0]", Value: "a"},
				{Key: "extras[home::items][list][2]", Value: "c"},
			},
			want: map[string]any{
				"home::items": map[string]any{"list": []any{"a", "b", "c"}},
			},
		},
		{
			name: "escaped opening bracket inside a key segment is a literal key char",
			pairs: []extrasPair{
				// decoded key contains: extras[weird\[name][x] where the first
				// unescaped ']' closes the segment; the escaped '\[' becomes '['.
				{Key: `extras[weird\[name][x]`, Value: "v"},
			},
			want: map[string]any{
				"weird[name": map[string]any{"x": "v"},
			},
		},
		{
			name: "escaped closing bracket inside a key segment is a literal key char",
			pairs: []extrasPair{
				{Key: `extras[weird\]name][x]`, Value: "v"},
			},
			want: map[string]any{
				"weird]name": map[string]any{"x": "v"},
			},
		},
		{
			name: "bare extras parameter carries a JSON object",
			pairs: []extrasPair{
				{Key: "extras", Value: `{"client::display":{"contentType":"text/markdown"}}`},
			},
			want: map[string]any{
				"client::display": map[string]any{"contentType": "text/markdown"},
			},
		},
		{
			name: "ordinary message and auth parameters are ignored",
			pairs: []extrasPair{
				{Key: "token", Value: "app-token"},
				{Key: "message", Value: "hello"},
				{Key: "title", Value: "hi"},
				{Key: "priority", Value: "1"},
				{Key: "appid", Value: "7"},
				{Key: "limit", Value: "100"},
				{Key: "foo.bar", Value: "not-an-extra"},
			},
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildExtrasFromPairs(tc.pairs)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestBuildExtrasFromPairs_Errors(t *testing.T) {
	cases := []struct {
		name  string
		pairs []extrasPair
		want  string
	}{
		{
			name: "duplicate leaf direct paths",
			pairs: []extrasPair{
				{Key: "client::notification.click.url", Value: "https://a"},
				{Key: "client::notification.click.url", Value: "https://b"},
			},
			want: "duplicate assignment",
		},
		{
			name: "same logical path via dot and bracket syntax",
			pairs: []extrasPair{
				{Key: "client::a.x", Value: "1"},
				{Key: "extras[client::a][x]", Value: "2"},
			},
			want: "duplicate assignment",
		},
		{
			name: "scalar assigned then extended as container",
			pairs: []extrasPair{
				{Key: "extras[a]", Value: "scalar"},
				{Key: "extras[a][b]", Value: "child"},
			},
			want: "conflicts",
		},
		{
			name: "container then scalar at parent",
			pairs: []extrasPair{
				{Key: "extras[a][b]", Value: "child"},
				{Key: "extras[a]", Value: "scalar"},
			},
			want: "conflicts",
		},
		{
			name: "map and array segments collide at one node",
			pairs: []extrasPair{
				{Key: "extras[a][b][c]", Value: "1"},
				{Key: "extras[a][0]", Value: "2"},
			},
			want: "conflicts",
		},
		{
			name: "duplicate indexed assignment",
			pairs: []extrasPair{
				{Key: "extras[a][0]", Value: "x"},
				{Key: "extras[a][0]", Value: "y"},
			},
			want: "duplicate assignment",
		},
		{
			name: "sparse array index is rejected",
			pairs: []extrasPair{
				{Key: "extras[a][2]", Value: "x"},
			},
			want: "missing array element",
		},
		{
			name: "unterminated bracket",
			pairs: []extrasPair{
				{Key: "extras[a[b", Value: "x"},
			},
			want: "unterminated",
		},
		{
			name: "invalid key escape",
			pairs: []extrasPair{
				{Key: `extras[a\q][b]`, Value: "x"},
			},
			want: "invalid escape",
		},
		{
			name: "empty dot segment",
			pairs: []extrasPair{
				{Key: "extras.a..b", Value: "x"},
			},
			want: "empty path segment",
		},
		{
			name: "bare extras JSON combined with path parameters",
			pairs: []extrasPair{
				{Key: "extras", Value: `{"a":{"b":1}}`},
				{Key: "extras[a][c]", Value: "2"},
			},
			want: "cannot combine",
		},
		{
			name: "bare extras value is not JSON object",
			pairs: []extrasPair{
				{Key: "extras", Value: `not-json`},
			},
			want: "must be a JSON object",
		},
		{
			name: "repeated bare extras parameter",
			pairs: []extrasPair{
				{Key: "extras", Value: `{"a":1}`},
				{Key: "extras", Value: `{"b":2}`},
			},
			want: `duplicate extras parameter`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := buildExtrasFromPairs(tc.pairs)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// extrasTestNotifier records the pushed message.
type extrasTestNotifier struct {
	calls int
	msg   *model.MessageExternal
}

func (n *extrasTestNotifier) Notify(_ uint, msg *model.MessageExternal) {
	n.calls++
	n.msg = msg
}

func newExtrasHandlerEngine(t *testing.T, a *MessageAPI, app *model.Application) *gin.Engine {
	t.Helper()
	mode.Set(mode.TestDev)
	g := gin.New()
	g.Use(gerror.Handler())
	g.Use(func(c *gin.Context) {
		auth.RegisterApplication(c, app)
		c.Next()
	})
	g.POST("/message", a.CreateMessage)
	return g
}

func doExtrasRequest(t *testing.T, g *gin.Engine, method, target, body, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	return rec
}

func decodeExtrasResponse(t *testing.T, rec *httptest.ResponseRecorder) model.MessageExternal {
	t.Helper()
	var msg model.MessageExternal
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &msg))
	return msg
}

const extrasSecretToken = "gtfya-SECRET-TOKEN-do-not-leak-0123456789"

func TestCreateMessage_QueryExtras_EncodedLinkAndDisplay(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	app := db.User(4).NewAppWithToken(7, extrasSecretToken)
	notifier := &extrasTestNotifier{}
	a := &MessageAPI{DB: db, Notifier: notifier}
	g := newExtrasHandlerEngine(t, a, app)

	clickURL := "https://monitor.example.com/alert/42?sev=high&team=ops"
	target := "/message?token=" + extrasSecretToken +
		"&message=" + qEscape("disk /dev/sda is full") +
		"&title=" + qEscape("Disk alert") +
		"&priority=7" +
		"&client::notification.click.url=" + qEscape(clickURL) +
		"&client::display.contentType=" + qEscape("text/markdown")

	rec := doExtrasRequest(t, g, http.MethodPost, target, "", "")
	require.Equal(t, 200, rec.Code, "body: %s", rec.Body.String())

	msg := decodeExtrasResponse(t, rec)
	wantExtras := map[string]any{
		"client::notification": map[string]any{
			"click": map[string]any{"url": clickURL},
		},
		"client::display": map[string]any{"contentType": "text/markdown"},
	}
	assert.Equal(t, wantExtras, msg.Extras)
	assert.Equal(t, "disk /dev/sda is full", msg.Message)
	assert.Equal(t, "Disk alert", msg.Title)
	require.NotNil(t, msg.Priority)
	assert.Equal(t, 7, *msg.Priority)

	require.Equal(t, 1, notifier.calls)
	assert.Equal(t, wantExtras, notifier.msg.Extras)

	stored, err := db.GetMessagesByApplication(7)
	require.NoError(t, err)
	require.Len(t, stored, 1)
	assert.JSONEq(t, `{"client::notification":{"click":{"url":"`+clickURL+`"}},"client::display":{"contentType":"text/markdown"}}`, string(stored[0].Extras))
}

func TestCreateMessage_FormExtras_BracketPathsAndArrays(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	app := db.User(4).NewAppWithToken(99, "app-token")
	notifier := &extrasTestNotifier{}
	a := &MessageAPI{DB: db, Notifier: notifier}
	g := newExtrasHandlerEngine(t, a, app)

	clickURL := "https://example.com/x?a=1&b=2"
	form := "message=" + qEscape("form message") +
		"&extras[client::notification][click][url]=" + qEscape(clickURL) +
		"&extras[client::display][contentType]=text%2Fmarkdown" +
		"&extras[monitor::tags][tag][]=cpu" +
		"&extras[monitor::tags][tag][]=disk" +
		"&extras[monitor::tags][tag][]=mem"
	rec := doExtrasRequest(t, g, http.MethodPost, "/message", form, "application/x-www-form-urlencoded")
	require.Equal(t, 200, rec.Code, "body: %s", rec.Body.String())

	msg := decodeExtrasResponse(t, rec)
	assert.Equal(t, map[string]any{
		"client::notification": map[string]any{
			"click": map[string]any{"url": clickURL},
		},
		"client::display": map[string]any{"contentType": "text/markdown"},
		"monitor::tags":   map[string]any{"tag": []any{"cpu", "disk", "mem"}},
	}, msg.Extras)
	require.Equal(t, 1, notifier.calls)
	assert.Equal(t, msg.Extras, notifier.msg.Extras)

	stored, err := db.GetMessagesByApplication(99)
	require.NoError(t, err)
	require.Len(t, stored, 1)
}

func TestCreateMessage_FormExtras_Multipart(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	app := db.User(4).NewAppWithToken(5, "app-token")
	notifier := &extrasTestNotifier{}
	a := &MessageAPI{DB: db, Notifier: notifier}
	g := newExtrasHandlerEngine(t, a, app)

	var body strings.Builder
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("message", "multipart message"))
	require.NoError(t, writer.WriteField("client::display.contentType", "text/plain"))
	require.NoError(t, writer.WriteField("extras[client::notification][click][url]", "https://m.example/"))
	require.NoError(t, writer.Close())

	rec := doExtrasRequest(t, g, http.MethodPost, "/message", body.String(), writer.FormDataContentType())
	require.Equal(t, 200, rec.Code, "body: %s", rec.Body.String())
	msg := decodeExtrasResponse(t, rec)
	assert.Equal(t, map[string]any{
		"client::display":      map[string]any{"contentType": "text/plain"},
		"client::notification": map[string]any{"click": map[string]any{"url": "https://m.example/"}},
	}, msg.Extras)
}

func TestCreateMessage_InvalidExtras_RejectedBeforeStoreAndPush(t *testing.T) {
	cases := []struct {
		name        string
		target      string
		body        string
		contentType string
		wantDesc    string
	}{
		{
			name: "duplicate extras leaf in query",
			target: "/message?token=" + extrasSecretToken + "&message=ok" +
				"&client::notification.click.url=https://a.example" +
				"&client::notification.click.url=https://b.example",
			wantDesc: "duplicate assignment",
		},
		{
			name:        "duplicate standard message field in form",
			target:      "/message",
			body:        "message=first&message=second",
			contentType: "application/x-www-form-urlencoded",
			wantDesc:    `parameter "message"`,
		},
		{
			name:        "duplicate message field across query and body",
			target:      "/message?message=from-query",
			body:        "message=from-body",
			contentType: "application/x-www-form-urlencoded",
			wantDesc:    `parameter "message"`,
		},
		{
			name:        "scalar container conflict",
			target:      "/message",
			body:        "message=ok&extras[ns]=scalar&extras[ns][child]=x",
			contentType: "application/x-www-form-urlencoded",
			wantDesc:    "conflicts",
		},
		{
			name:        "duplicate nested path across query and form channels",
			target:      "/message?client::ns.x=query-value",
			body:        "message=ok&client::ns.x=body-value",
			contentType: "application/x-www-form-urlencoded",
			wantDesc:    "duplicate assignment",
		},
		{
			name:     "malformed bracket key",
			target:   "/message?message=ok&extras%5Bns%5Bbad=1",
			wantDesc: "unterminated",
		},
		{
			name:        "json content type with query extras is a conflict",
			target:      "/message?client::display.contentType=text/markdown",
			body:        `{"message":"ok","extras":{"client::display":{"contentType":"text/plain"}}}`,
			contentType: "application/json",
			wantDesc:    "must be sent in the JSON body",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := testdb.NewDB(t)
			defer db.Close()
			app := db.User(4).NewAppWithToken(7, extrasSecretToken)
			notifier := &extrasTestNotifier{}
			a := &MessageAPI{DB: db, Notifier: notifier}
			g := newExtrasHandlerEngine(t, a, app)

			rec := doExtrasRequest(t, g, http.MethodPost, tc.target, tc.body, tc.contentType)

			assert.Equal(t, 400, rec.Code, "body: %s", rec.Body.String())
			var errResp model.Error
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errResp), "body: %s", rec.Body.String())
			assert.Equal(t, 400, errResp.ErrorCode)
			assert.Contains(t, errResp.ErrorDescription, tc.wantDesc)
			// The token must never appear in the error response.
			assert.NotContains(t, rec.Body.String(), extrasSecretToken)
			assert.NotContains(t, errResp.ErrorDescription, extrasSecretToken)
			assert.NotContains(t, errResp.ErrorDescription, "token=")

			msgs, err := db.GetMessagesByApplication(7)
			require.NoError(t, err)
			assert.Empty(t, msgs)
			assert.Equal(t, 0, notifier.calls)
		})
	}
}

func TestCreateMessage_JSONExtras_StillSupported(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	app := db.User(4).NewAppWithToken(8, "app-token")
	notifier := &extrasTestNotifier{}
	a := &MessageAPI{DB: db, Notifier: notifier}
	g := newExtrasHandlerEngine(t, a, app)

	body := `{"message":"json msg","title":"json title","priority":3,` +
		`"extras":{"client::notification":{"click":{"url":"https://json.example/"}}}}`
	rec := doExtrasRequest(t, g, http.MethodPost, "/message", body, "application/json")
	require.Equal(t, 200, rec.Code, "body: %s", rec.Body.String())

	msg := decodeExtrasResponse(t, rec)
	assert.Equal(t, map[string]any{
		"client::notification": map[string]any{"click": map[string]any{"url": "https://json.example/"}},
	}, msg.Extras)
	require.Equal(t, 1, notifier.calls)
}
