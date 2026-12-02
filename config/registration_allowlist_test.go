package config

import (
	"os"
	"testing"

	"github.com/gotify/server/v3/mode"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegistrationAllowlistEnvParsed(t *testing.T) {
	mode.Set(mode.TestDev)
	t.Setenv(EnvRegistration, "true")
	t.Setenv(EnvRegistrationAllowlist, "alice, Bob,café")

	conf, logs := Get()
	var fatals []FutureLog
	for _, entry := range logs {
		if entry.Level == zerolog.FatalLevel {
			fatals = append(fatals, entry)
		}
	}
	assert.Empty(t, fatals)
	assert.True(t, conf.Registration)
	// parseList trims leading spaces of CSV fields.
	assert.Equal(t, []string{"alice", "Bob", "café"}, conf.RegistrationAllowlist)
}

func TestRegistrationAllowlistValidationRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty entry", raw: "alice,,bob", want: "entry at position 2 is empty"},
		{name: "duplicate exact", raw: "alice,alice", want: "duplicate registration allowlist entry"},
		{name: "duplicate case", raw: "Alice,alice", want: "duplicate registration allowlist entry"},
		{name: "duplicate unicode normalization", raw: "café,café", want: "duplicate registration allowlist entry"},
		{name: "duplicate case and normalization", raw: "CAFÉ,café", want: "duplicate registration allowlist entry"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mode.Set(mode.TestDev)
			t.Setenv(EnvRegistrationAllowlist, tc.raw)

			_, logs := Get()
			var fatals []FutureLog
			for _, entry := range logs {
				if entry.Level == zerolog.FatalLevel {
					fatals = append(fatals, entry)
				}
			}
			require.Len(t, fatals, 1)
			assert.Contains(t, fatals[0].Msg, "invalid registration allowlist")
			assert.Contains(t, fatals[0].Msg, tc.want)
		})
	}
}

func TestRegistrationAllowlistFileEnv(t *testing.T) {
	mode.Set(mode.TestDev)
	dir := t.TempDir()
	path := dir + "/allowlist"
	require.NoError(t, os.WriteFile(path, []byte("file-user,other-user\n"), 0o600))
	t.Setenv(EnvRegistrationAllowlist+"_FILE", path)

	conf, logs := Get()
	for _, entry := range logs {
		if entry.Level == zerolog.FatalLevel {
			t.Fatalf("unexpected fatal: %s", entry.Msg)
		}
	}
	assert.Equal(t, []string{"file-user", "other-user"}, conf.RegistrationAllowlist)
}
