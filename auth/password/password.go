package password

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"

	"golang.org/x/crypto/bcrypt"
)

// MaxPasswordLength is the maximum accepted password length in bytes.
// It bounds the work spent hashing a single request while still allowing
// passphrases far beyond bcrypt's own 72-byte limit.
const MaxPasswordLength = 512

// schemeV2Prefix marks hashes created with the sha256 pre-hashing scheme.
// Hashes without this prefix are legacy plain-bcrypt hashes and are still
// accepted on login; they are upgraded to the new scheme on password change.
const schemeV2Prefix = "v2:"

// ErrPasswordTooLong is returned when a password exceeds MaxPasswordLength.
var ErrPasswordTooLong = errors.New("password must not be longer than 512 bytes")

func ValidateNewPassword(pw string) error {
	if pw == "" {
		return errors.New("password must not be empty")
	}
	if len([]byte(pw)) > MaxPasswordLength {
		return ErrPasswordTooLong
	}
	return nil
}

// preHash derives a fixed-size, bcrypt-safe representation of the password.
// Hex-encoding the SHA-256 digest yields 64 bytes, which fits bcrypt's
// 72-byte input limit, so passwords of any (validated) length are hashed
// in full instead of being truncated.
func preHash(pw []byte) []byte {
	sum := sha256.Sum256(pw)
	out := make([]byte, hex.EncodedLen(len(sum)))
	hex.Encode(out, sum[:])
	return out
}

// CreatePassword returns a hashed version of the given password.
// The result carries the v2: scheme prefix so it can be told apart from
// legacy plain-bcrypt hashes.
func CreatePassword(pw string, strength int) ([]byte, error) {
	if err := ValidateNewPassword(pw); err != nil {
		return nil, err
	}
	hashedPassword, err := bcrypt.GenerateFromPassword(preHash([]byte(pw)), strength)
	if err != nil {
		return nil, err
	}
	return append([]byte(schemeV2Prefix), hashedPassword...), nil
}

// ComparePassword compares a hashed password with its possible plaintext equivalent.
// Both the current v2: scheme and legacy plain-bcrypt hashes are supported.
func ComparePassword(hashedPassword, password []byte) bool {
	if len(hashedPassword) > len(schemeV2Prefix) && subtle.ConstantTimeCompare(hashedPassword[:len(schemeV2Prefix)], []byte(schemeV2Prefix)) == 1 {
		return bcrypt.CompareHashAndPassword(hashedPassword[len(schemeV2Prefix):], preHash(password)) == nil
	}
	return bcrypt.CompareHashAndPassword(hashedPassword, password) == nil
}
