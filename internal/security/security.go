package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const encryptedPrefix = "enc:v1:"

const (
	MinPasswordLength = 10
	MaxPasswordLength = 256
)

type Cipher struct {
	aead cipher.AEAD
}

// readMasterKey accepts either the base64 encoding written by this program or
// a legacy raw 32-byte key. It retries briefly so a concurrent creator that has
// opened master.key with O_EXCL but not finished writing is not misread.
func readMasterKey(path string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 10; attempt++ {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		text := strings.TrimSpace(string(raw))
		if decoded, decodeErr := base64.RawURLEncoding.DecodeString(text); decodeErr == nil && len(decoded) == 32 {
			return decoded, nil
		}
		if len(raw) == 32 {
			return raw, nil
		}
		lastErr = errors.New("master key must contain 32 bytes")
		time.Sleep(20 * time.Millisecond)
	}
	return nil, lastErr
}

func LoadOrCreateCipher(dataDir string) (*Cipher, error) {
	path := filepath.Join(dataDir, "master.key")
	key, err := readMasterKey(path)
	if errors.Is(err, os.ErrNotExist) {
		generated := make([]byte, 32)
		if _, err = rand.Read(generated); err != nil {
			return nil, fmt.Errorf("generate master key: %w", err)
		}
		encoded := []byte(base64.RawURLEncoding.EncodeToString(generated))
		// O_EXCL makes first-time key creation atomic across processes (for
		// example the service and the local password-reset CLI starting at once).
		file, openErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		switch {
		case errors.Is(openErr, os.ErrExist):
			key, err = readMasterKey(path)
			if err != nil {
				return nil, fmt.Errorf("read master key: %w", err)
			}
		case openErr != nil:
			return nil, fmt.Errorf("create master key: %w", openErr)
		default:
			_, writeErr := file.Write(encoded)
			closeErr := file.Close()
			if writeErr != nil || closeErr != nil {
				_ = os.Remove(path)
				if writeErr != nil {
					return nil, fmt.Errorf("write master key: %w", writeErr)
				}
				return nil, fmt.Errorf("close master key: %w", closeErr)
			}
			key = generated
		}
	} else if err != nil {
		return nil, fmt.Errorf("read master key: %w", err)
	}

	if len(key) != 32 {
		return nil, fmt.Errorf("master key must contain 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Cipher{aead: aead}, nil
}

func (c *Cipher) Encrypt(plaintext string) (string, error) {
	// Never treat a plaintext value that happens to start with the version
	// prefix as already encrypted; only the empty string is stored as-is.
	if plaintext == "" {
		return plaintext, nil
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return encryptedPrefix + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (c *Cipher) Decrypt(value string) (string, error) {
	if value == "" || !strings.HasPrefix(value, encryptedPrefix) {
		return value, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(value, encryptedPrefix))
	if err != nil || len(raw) < c.aead.NonceSize() {
		return "", errors.New("invalid encrypted value")
	}
	nonce, ciphertext := raw[:c.aead.NonceSize()], raw[c.aead.NonceSize():]
	plain, err := c.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", errors.New("unable to decrypt value with current master key")
	}
	return string(plain), nil
}

func IsEncrypted(value string) bool {
	return strings.HasPrefix(value, encryptedPrefix)
}

func NewToken(bytes int) (string, error) {
	raw := make([]byte, bytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ValidatePassword enforces the shared password policy (10 to 256 characters,
// counted as Unicode code points so non-ASCII passwords are measured fairly).
func ValidatePassword(password string) error {
	length := utf8.RuneCountInString(password)
	if length < MinPasswordLength {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLength)
	}
	if length > MaxPasswordLength {
		return fmt.Errorf("password must be at most %d characters", MaxPasswordLength)
	}
	return nil
}

func HashPassword(password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}
	return hashPassword(password)
}

func HashLegacyPassword(password string) (string, error) {
	return hashPassword(password)
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	memory, iterations, parallelism, keyLen := uint32(64*1024), uint32(3), uint8(2), uint32(32)
	hash := argon2.IDKey([]byte(password), salt, iterations, memory, parallelism, keyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memory, iterations, parallelism,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash)), nil
}

func VerifyPassword(encoded, password string) bool {
	if utf8.RuneCountInString(password) > MaxPasswordLength {
		return false
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return subtle.ConstantTimeCompare([]byte(encoded), []byte(password)) == 1
	}
	var memory, iterations uint32
	var parallelism uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &parallelism); err != nil {
		return false
	}
	// Bound the parameters read from storage: a malformed or tampered hash must
	// never be able to exhaust memory/CPU or panic inside argon2.IDKey.
	const (
		minMemory      = 8 * 1024
		maxMemory      = 256 * 1024
		maxIterations  = 10
		maxParallelism = 8
	)
	if memory < minMemory || memory > maxMemory || iterations < 1 || iterations > maxIterations || parallelism < 1 || parallelism > maxParallelism {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expected) < 16 || len(expected) > 64 {
		return false
	}
	actual := argon2.IDKey([]byte(password), salt, iterations, memory, parallelism, uint32(len(expected)))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}
