// Package password stores passwords as salted PBKDF2-SHA256: "pbkdf2-sha256$<iter>$<salt>$<hash>" (base64).
package password

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

const (
	iterations = 600_000 // OWASP 2023 recommendation for PBKDF2-HMAC-SHA256
	saltLen    = 16
	keyLen     = 32
	prefix     = "pbkdf2-sha256"
)

var b64 = base64.RawStdEncoding

// Hash returns a new salted hash of the password.
func Hash(pw string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, pw, salt, iterations, keyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s$%d$%s$%s", prefix, iterations, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// HashPassword is an alias for Hash.
func HashPassword(pw string) (string, error) {
	return Hash(pw)
}

// Verify checks pw against a stored hash in constant time. Malformed hashes never match.
func Verify(pw, stored string) bool {
	p := strings.Split(stored, "$")
	if len(p) != 4 || p[0] != prefix {
		return false
	}
	iter, err1 := strconv.Atoi(p[1])
	salt, err2 := b64.DecodeString(p[2])
	want, err3 := b64.DecodeString(p[3])
	if err1 != nil || err2 != nil || err3 != nil || iter < 1 || iter > 10_000_000 || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// dummy is verified against when the user does not exist, so timing does not reveal usernames.
var dummy, _ = Hash("timing-equaliser")

// VerifyDummy spends the same time as a real Verify and always returns false.
func VerifyDummy(pw string) bool { Verify(pw, dummy); return false }
