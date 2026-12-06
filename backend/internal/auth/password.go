// Package auth implements the owner login: password hashing, sessions,
// login rate limit, the Connect interceptor and the HTTP middleware.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters for new hashes. They follow the plan: 64 MiB, 3 passes,
// 2 lanes, 16-byte salt, 32-byte key.
const (
	argonMemoryKiB = 64 * 1024
	argonTime      = 3
	argonThreads   = 2
	argonSaltLen   = 16
	argonKeyLen    = 32

	// Limits for parameters read from a stored hash. They protect the server
	// from a corrupt row that would ask for huge memory.
	maxArgonMemoryKiB = 512 * 1024
	maxArgonTime      = 20
	maxArgonThreads   = 16
)

var (
	// ErrInvalidHash means the stored hash is not a valid Argon2id PHC string.
	ErrInvalidHash = errors.New("invalid password hash")
	// ErrPasswordMismatch means the password does not match the hash.
	ErrPasswordMismatch = errors.New("password does not match")
)

var b64 = base64.RawStdEncoding

// HashPassword returns an Argon2id hash as a PHC string:
// $argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("read random salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemoryKiB, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// VerifyPassword checks a password against a PHC string. It returns nil on a
// match, ErrPasswordMismatch on a wrong password and ErrInvalidHash when the
// hash cannot be parsed. The key comparison takes constant time.
func VerifyPassword(password, encoded string) error {
	// "", "argon2id", "v=19", "m=..,t=..,p=..", salt, key
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return ErrInvalidHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return ErrInvalidHash
	}
	var memory, time uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &threads); err != nil {
		return ErrInvalidHash
	}
	if memory == 0 || memory > maxArgonMemoryKiB || time == 0 || time > maxArgonTime ||
		threads == 0 || threads > maxArgonThreads {
		return ErrInvalidHash
	}
	salt, err := b64.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return ErrInvalidHash
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return ErrInvalidHash
	}
	got := argon2.IDKey([]byte(password), salt, time, memory, threads, uint32(len(want))) //nolint:gosec // length is bounded by the decoded hash
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrPasswordMismatch
	}
	return nil
}
