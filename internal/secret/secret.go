// Package secret protects values Kaze must keep but never show: it encrypts
// small secrets before they are stored and creates the random one-time tokens
// used in setup links.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
)

// KeySize is the length in bytes of the encryption key (AES-256).
const KeySize = 32

// tokenSize is the length in bytes of a one-time token before encoding.
const tokenSize = 32

// Errors returned by this package.
var (
	// ErrKeySize is returned when the encryption key has the wrong length.
	ErrKeySize = errors.New("secret: encryption key must be 32 bytes")
	// ErrMalformed is returned when a sealed value cannot be opened: it is
	// too short, was changed, or was sealed with a different key.
	ErrMalformed = errors.New("secret: sealed value cannot be opened")
)

// Sealer encrypts small secrets (TOTP secrets now; registry passwords and
// Compose files later) with AES-256-GCM before they go into the database.
type Sealer struct {
	aead cipher.AEAD
}

// NewSealer builds a Sealer from a 32-byte key. It returns ErrKeySize for any
// other key length.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != KeySize {
		return nil, ErrKeySize
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("creating cipher: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("creating gcm mode: %w", err)
	}

	return &Sealer{aead: aead}, nil
}

// Seal encrypts plaintext. A fresh random nonce is stored in front of the
// ciphertext, so sealing the same value twice gives different results.
func (s *Sealer) Seal(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generating nonce: %w", err)
	}

	return s.aead.Seal(nonce, nonce, plaintext, nil), nil
}

// Open decrypts a value produced by Seal. It returns ErrMalformed when the
// value was changed or sealed with another key.
func (s *Sealer) Open(sealed []byte) ([]byte, error) {
	n := s.aead.NonceSize()
	if len(sealed) < n {
		return nil, ErrMalformed
	}

	plaintext, err := s.aead.Open(nil, sealed[:n], sealed[n:], nil)
	if err != nil {
		// The cipher error carries no detail worth keeping.
		return nil, ErrMalformed
	}

	return plaintext, nil
}

// NewToken returns a random URL-safe token and the hash to store for it. The
// token itself is shown once and never stored.
func NewToken() (token string, hash []byte, err error) {
	raw := make([]byte, tokenSize)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("generating token: %w", err)
	}

	token = base64.RawURLEncoding.EncodeToString(raw)

	return token, HashToken(token), nil
}

// HashToken returns the stored form of a token. Tokens carry 256 bits of
// randomness, so a plain SHA-256 is enough: there is nothing to brute force.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))

	return sum[:]
}

// NewKey returns a new random key for KAZE_SECRET_KEY, base64 encoded.
func NewKey() (string, error) {
	raw := make([]byte, KeySize)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating key: %w", err)
	}

	return base64.StdEncoding.EncodeToString(raw), nil
}
