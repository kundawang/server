package password

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestPasswordSuccess(t *testing.T) {
	password, err := CreatePassword("secret", 5)
	require.NoError(t, err)
	assert.Equal(t, true, ComparePassword(password, []byte("secret")))
}

func TestPasswordFailure(t *testing.T) {
	password, err := CreatePassword("secret", 5)
	require.NoError(t, err)
	assert.Equal(t, false, ComparePassword(password, []byte("secretx")))
}

func TestCreatePasswordRejectsTooLongPassword(t *testing.T) {
	_, err := CreatePassword(strings.Repeat("a", MaxPasswordLength+1), 5)
	assert.ErrorIs(t, err, ErrPasswordTooLong)
}

func TestValidateNewPassword(t *testing.T) {
	assert.Error(t, ValidateNewPassword(""))
	assert.NoError(t, ValidateNewPassword(strings.Repeat("a", MaxPasswordLength)))
	assert.ErrorIs(t, ValidateNewPassword(strings.Repeat("a", MaxPasswordLength+1)), ErrPasswordTooLong)
}

func TestCreatePasswordAcceptsLongPassword(t *testing.T) {
	password, err := CreatePassword(strings.Repeat("a", 100), 5)
	require.NoError(t, err)
	assert.Equal(t, true, ComparePassword(password, []byte(strings.Repeat("a", 100))))
}

func TestLongPasswordsDifferingOnlyAfterByte72AreDistinct(t *testing.T) {
	// 80 bytes each, identical up to the final byte: naive truncation would
	// make these equivalent.
	pwA := strings.Repeat("a", 79) + "1"
	pwB := strings.Repeat("a", 79) + "2"

	hashA, err := CreatePassword(pwA, 5)
	require.NoError(t, err)
	hashB, err := CreatePassword(pwB, 5)
	require.NoError(t, err)

	assert.Equal(t, true, ComparePassword(hashA, []byte(pwA)))
	assert.Equal(t, true, ComparePassword(hashB, []byte(pwB)))
	assert.Equal(t, false, ComparePassword(hashA, []byte(pwB)))
	assert.Equal(t, false, ComparePassword(hashB, []byte(pwA)))
}

func TestMultibyteLongPassword(t *testing.T) {
	// Well past 72 bytes once UTF-8 encoded.
	pw := strings.Repeat("密码🔒", 20)
	hash, err := CreatePassword(pw, 5)
	require.NoError(t, err)
	assert.Equal(t, true, ComparePassword(hash, []byte(pw)))
	assert.Equal(t, false, ComparePassword(hash, []byte(strings.Repeat("密码🔒", 19)+"密码🔓")))
}

func TestNewHashesCarrySchemePrefix(t *testing.T) {
	hash, err := CreatePassword("secret", 5)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(hash), schemeV2Prefix))
}

func TestLegacyBcryptHashStillVerifies(t *testing.T) {
	// Simulate an account created before the v2 scheme existed.
	legacy, err := bcrypt.GenerateFromPassword([]byte("secret"), 5)
	require.NoError(t, err)
	assert.False(t, strings.HasPrefix(string(legacy), schemeV2Prefix))

	assert.Equal(t, true, ComparePassword(legacy, []byte("secret")))
	assert.Equal(t, false, ComparePassword(legacy, []byte("wrong")))
}

func TestLegacyHashWithLongCandidateDoesNotMatch(t *testing.T) {
	legacy, err := bcrypt.GenerateFromPassword([]byte("secret"), 5)
	require.NoError(t, err)
	assert.Equal(t, false, ComparePassword(legacy, []byte(strings.Repeat("a", 100))))
}
