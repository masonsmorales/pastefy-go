package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

// Argon2id parameters, the OWASP Password Storage Cheat Sheet minimum. They match the Java server's PasswordHasher so
// hashes work in both directions.
const (
	argonMemoryKiB   = 19 * 1024
	argonIterations  = 2
	argonParallelism = 1
	argonSaltBytes   = 16
	argonHashBytes   = 32
)

// dummyHash is verified when a username doesn't exist, so a sign-in takes the same time either way. It is made on
// first use so commands that never verify a password don't pay for it.
var dummyHash = sync.OnceValue(func() string { return HashPassword("pastefy-dummy-password-for-timing") })

// HashPassword hashes a password with Argon2id and encodes it in PHC string format:
// $argon2id$v=19$m=19456,t=2,p=1$<salt>$<hash> (standard base64 without padding).
func HashPassword(password string) string {
	salt := make([]byte, argonSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		panic(err)
	}
	out := argon2.IDKey([]byte(password), salt, argonIterations, argonMemoryKiB, argonParallelism, argonHashBytes)
	return "$argon2id$v=19$m=" + strconv.Itoa(argonMemoryKiB) + ",t=" + strconv.Itoa(argonIterations) +
		",p=" + strconv.Itoa(argonParallelism) + "$" + base64.RawStdEncoding.EncodeToString(salt) + "$" +
		base64.RawStdEncoding.EncodeToString(out)
}

// VerifyPassword checks a password against an encoded hash. A nil hash (no such account) still spends the time of
// one verification and returns false.
func VerifyPassword(password string, encoded *string) bool {
	if encoded == nil {
		verifyEncoded(password, dummyHash())
		return false
	}
	return verifyEncoded(password, *encoded)
}

func verifyEncoded(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	// Java's String.split drops trailing empty strings; do the same so the same hashes are accepted
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	// ["", "argon2id", "v=19", "m=..,t=..,p=..", salt, hash]
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	m, t, p := 0, 0, 0
	for _, kv := range strings.Split(parts[3], ",") {
		x := strings.Split(kv, "=")
		if len(x) < 2 {
			return false
		}
		n, err := strconv.ParseInt(x[1], 10, 32)
		if err != nil {
			return false
		}
		switch x[0] {
		case "m":
			m = int(n)
		case "t":
			t = int(n)
		case "p":
			p = int(n)
		default:
			return false
		}
	}
	if m < 8 || m > 1024*1024 || t < 1 || t > 20 || p < 1 || p > 16 {
		return false
	}
	salt, err1 := decodeB64(parts[4])
	expected, err2 := decodeB64(parts[5])
	// BouncyCastle refuses outputs shorter than 4 bytes
	if err1 != nil || err2 != nil || len(expected) < 4 {
		return false
	}
	actual := argon2.IDKey([]byte(password), salt, uint32(t), uint32(m), uint8(p), uint32(len(expected)))
	return subtle.ConstantTimeCompare(expected, actual) == 1
}

// decodeB64 decodes standard base64 with or without padding, as Java's Base64 decoder does.
func decodeB64(s string) ([]byte, error) {
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
}
