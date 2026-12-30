package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"

	"github.com/google/uuid"
)

// Vault encrypts secrets before they go into the database. Its key comes from
// SECRET_KEY, so a copy of the database alone does not reveal them.
// shortcut: one key without rotation, add a key ID to the output when SECRET_KEY
// must be replaceable without reinstalling every server.
type Vault struct{ aead cipher.AEAD }

// NewVault derives the encryption key from secretKey.
func NewVault(secretKey string) (*Vault, error) {
	key, err := hkdf.Key(sha256.New, []byte(secretKey), nil, "jentera database secrets v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	return &Vault{aead}, err
}

// Seal encrypts plain. label says what it is and whose (such as "login-key <id>"),
// and Open needs the same label, so a value copied to another row does not open.
func (v *Vault) Seal(label string, plain []byte) []byte {
	return v.aead.Seal(nil, nil, plain, []byte(label))
}

// Open decrypts what Seal returned for the same label.
func (v *Vault) Open(label string, sealed []byte) ([]byte, error) {
	plain, err := v.aead.Open(nil, nil, sealed, []byte(label))
	if err != nil {
		return nil, errors.New("cannot decrypt " + label + "; was SECRET_KEY changed?")
	}
	return plain, nil
}

// RandomToken returns a URL-safe token with 256 bits of randomness.
func RandomToken() string {
	b := make([]byte, 32)
	rand.Read(b) //nolint:errcheck // never fails since Go 1.24
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashToken is what the database keeps of a token.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// NewID returns a UUIDv7, which sorts in creation order.
func NewID() uuid.UUID {
	return uuid.Must(uuid.NewV7())
}
