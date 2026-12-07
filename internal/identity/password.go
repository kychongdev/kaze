package identity

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Password length limits. The upper bound keeps the cost of hashing known.
const (
	minPasswordLength = 12
	maxPasswordLength = 128
)

// argon2id parameters (RFC 9106, second recommended option).
const (
	argonTime    uint32 = 3
	argonMemory  uint32 = 64 * 1024 // KiB
	argonThreads uint8  = 4
	argonKeyLen  uint32 = 32
	argonSaltLen        = 16
)

// Limits accepted when reading a stored hash, so a corrupted row cannot make
// a login allocate or compute without bound.
const (
	maxArgonTime   uint32 = 10
	maxArgonMemory uint32 = 1024 * 1024 // KiB
	maxArgonKeyLen        = 64
)

// encodedHashParts is the number of "$"-separated fields in an encoded hash.
const encodedHashParts = 6

// errMalformedHash is returned when a stored password hash cannot be read.
var errMalformedHash = errors.New("identity: stored password hash is malformed")

// hashPassword returns an argon2id hash in the standard encoded form. It
// returns ErrPasswordLength when the password is outside the allowed length.
func hashPassword(password string) (string, error) {
	tooShort := utf8.RuneCountInString(password) < minPasswordLength
	tooLong := len(password) > maxPasswordLength

	if tooShort || tooLong {
		return "", ErrPasswordLength
	}

	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generating salt: %w", err)
	}

	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)

	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argonMemory,
		argonTime,
		argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// verifyPassword reports whether password matches the encoded hash. The
// comparison takes the same time whether or not it matches.
func verifyPassword(encoded, password string) (bool, error) {
	if len(password) > maxPasswordLength {
		return false, nil
	}

	hash, err := parseHash(encoded)
	if err != nil {
		return false, err
	}

	got := argon2.IDKey([]byte(password), hash.salt, hash.passes, hash.memory, hash.threads, hash.keyLen)

	return subtle.ConstantTimeCompare(got, hash.key) == 1, nil
}

// argonHash is a stored password hash, taken apart.
type argonHash struct {
	memory  uint32
	passes  uint32
	threads uint8
	salt    []byte
	key     []byte
	// keyLen is len(key) in the type argon2 takes.
	keyLen uint32
}

// isCostSane reports whether the cost settings are ones Kaze could have
// written.
func (h argonHash) isCostSane() bool {
	isTimeSane := h.passes > 0 && h.passes <= maxArgonTime
	isMemorySane := h.memory > 0 && h.memory <= maxArgonMemory

	return isTimeSane && isMemorySane && h.threads > 0
}

// parseHash reads a hash written by hashPassword. It refuses costs that are
// far above what Kaze writes, so a tampered row cannot make one login use
// gigabytes of memory.
func parseHash(encoded string) (argonHash, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != encodedHashParts || parts[1] != "argon2id" {
		return argonHash{}, errMalformedHash
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return argonHash{}, errMalformedHash
	}

	var hash argonHash
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &hash.memory, &hash.passes, &hash.threads); err != nil {
		return argonHash{}, errMalformedHash
	}

	if !hash.isCostSane() {
		return argonHash{}, errMalformedHash
	}

	var err error

	if hash.salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil {
		return argonHash{}, errMalformedHash
	}

	if hash.key, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil {
		return argonHash{}, errMalformedHash
	}

	keyLen := len(hash.key)
	if keyLen == 0 || keyLen > maxArgonKeyLen {
		return argonHash{}, errMalformedHash
	}

	// The check above keeps the length far inside uint32.
	hash.keyLen = uint32(keyLen)

	return hash, nil
}

// dummyHash is a hash of a throwaway password, made on first use.
var dummyHash = sync.OnceValues(func() (string, error) {
	return hashPassword("kaze-dummy-password-for-timing")
})

// burnPasswordCheck spends the time of one real verification. It is called
// when there is no hash to check against, so that how long a login takes does
// not reveal whether the email exists.
func burnPasswordCheck(password string) error {
	hash, err := dummyHash()
	if err != nil {
		return fmt.Errorf("preparing dummy hash: %w", err)
	}

	if _, err := verifyPassword(hash, password); err != nil {
		return fmt.Errorf("verifying against dummy hash: %w", err)
	}

	return nil
}
