package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotify/server/v3/database"
	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantCode int
		stdout   string // substring expected on stdout
		stderr   string // substring expected on stderr
	}{
		{"version", []string{"version"}, 0, "Version: ", ""},
		{"unknown command", []string{"bogus"}, 2, "", "unknown command"},
		{"unknown flag", []string{"--nope"}, 2, "", "not defined"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(c.args, &stdout, &stderr)
			assert.Equal(t, c.wantCode, code)
			assert.Contains(t, stdout.String(), c.stdout)
			assert.Contains(t, stderr.String(), c.stderr)
		})
	}
}

func TestMigrateMessagesCommandRequiresConfiguration(t *testing.T) {
	t.Setenv("GOTIFY_DATABASE_CONNECTION", filepath.Join(t.TempDir(), "main.db"))
	t.Setenv("GOTIFY_CONFIG_FILE", os.DevNull)
	// Each test starts without a messages connection.
	t.Setenv("GOTIFY_DATABASE_MESSAGES_CONNECTION", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{"migrate-messages"}, &stdout, &stderr)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr.String(), "separate message database connection is required")
}

func TestMergeMessagesCommandRequiresConfiguration(t *testing.T) {
	t.Setenv("GOTIFY_DATABASE_CONNECTION", filepath.Join(t.TempDir(), "main.db"))
	t.Setenv("GOTIFY_CONFIG_FILE", os.DevNull)
	t.Setenv("GOTIFY_DATABASE_MESSAGES_CONNECTION", "")

	var stdout, stderr bytes.Buffer
	code := run([]string{"merge-messages"}, &stdout, &stderr)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr.String(), "separate message database connection is required")
}

func TestMigrateAndMergeMessagesCommands(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.db")
	msgPath := filepath.Join(dir, "messages.db")

	// Create a single-file database through the server itself.
	seed, err := database.New("sqlite3", mainPath, "admin", "pw", 5, true, time.Now)
	require.NoError(t, err)
	user := &model.User{Name: "alice", Pass: []byte{1}}
	require.NoError(t, seed.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A", Name: "app"}
	require.NoError(t, seed.CreateApplication(app))
	for i := 0; i < 3; i++ {
		require.NoError(t, seed.CreateMessage(&model.Message{ApplicationID: app.ID}))
	}
	seed.Close()

	t.Setenv("GOTIFY_CONFIG_FILE", os.DevNull)
	t.Setenv("GOTIFY_DATABASE_CONNECTION", mainPath)
	t.Setenv("GOTIFY_DATABASE_MESSAGES_CONNECTION", msgPath)

	var stdout, stderr bytes.Buffer
	code := run([]string{"migrate-messages"}, &stdout, &stderr)
	require.Equal(t, 0, code, stderr.String())
	assert.Contains(t, stdout.String(), "separate message database")

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"migrate-messages"}, &stdout, &stderr)
	require.Equal(t, 0, code, stderr.String())
	assert.Contains(t, stdout.String(), "nothing to do")

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"merge-messages"}, &stdout, &stderr)
	require.Equal(t, 0, code, stderr.String())
	assert.Contains(t, stdout.String(), "back into the main database")

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"merge-messages"}, &stdout, &stderr)
	require.Equal(t, 0, code, stderr.String())
	assert.Contains(t, stdout.String(), "nothing to do")
}
