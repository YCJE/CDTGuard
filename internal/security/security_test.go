package security

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("Correct-Horse-42!")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(hash, "Correct-Horse-42!") {
		t.Fatal("expected password to verify")
	}
	if VerifyPassword(hash, "wrong-password") {
		t.Fatal("wrong password must not verify")
	}
}

func TestLegacyShortPasswordCanBeUpgraded(t *testing.T) {
	hash, err := HashLegacyPassword("short")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword(hash, "short") {
		t.Fatal("legacy short password should still verify during migration")
	}
}

func TestCipherPersistsMasterKey(t *testing.T) {
	dir := t.TempDir()
	first, err := LoadOrCreateCipher(dir)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := first.Encrypt("sensitive-value")
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateCipher(dir)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := second.Decrypt(encrypted)
	if err != nil || plain != "sensitive-value" {
		t.Fatalf("decrypt = %q, %v", plain, err)
	}
	info, err := os.Stat(filepath.Join(dir, "master.key"))
	if err != nil || info.Size() == 0 {
		t.Fatal("master key was not persisted")
	}
}

func TestEncryptDoesNotSkipValuesWithEncryptedPrefix(t *testing.T) {
	cipher, err := LoadOrCreateCipher(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A plaintext secret may legitimately start with the version prefix.
	value := "enc:v1:plain-secret-that-looks-encrypted"
	encrypted, err := cipher.Encrypt(value)
	if err != nil {
		t.Fatal(err)
	}
	if encrypted == value || !IsEncrypted(encrypted) {
		t.Fatalf("value starting with prefix must still be encrypted, got %q", encrypted)
	}
	plain, err := cipher.Decrypt(encrypted)
	if err != nil || plain != value {
		t.Fatalf("decrypt = %q, %v", plain, err)
	}
	if _, err = cipher.Decrypt("enc:v1:not-valid-ciphertext"); err == nil {
		t.Fatal("tampered ciphertext must fail to decrypt")
	}
}

func TestConcurrentLoadOrCreateCipherSharesOneKey(t *testing.T) {
	dir := t.TempDir()
	const workers = 8
	ciphers := make([]*Cipher, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			ciphers[index], errs[index] = LoadOrCreateCipher(dir)
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
	}
	encrypted, err := ciphers[0].Encrypt("shared-secret")
	if err != nil {
		t.Fatal(err)
	}
	for i, cipher := range ciphers {
		plain, err := cipher.Decrypt(encrypted)
		if err != nil || plain != "shared-secret" {
			t.Fatalf("worker %d cannot decrypt: %q, %v", i, plain, err)
		}
	}
}

func TestPasswordPolicyBounds(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("password shorter than minimum must be rejected")
	}
	if _, err := HashPassword(strings.Repeat("a", MaxPasswordLength+1)); err == nil {
		t.Fatal("password longer than maximum must be rejected")
	}
	if _, err := HashPassword(strings.Repeat("密", MaxPasswordLength+1)); err == nil {
		t.Fatal("maximum must be measured in characters, not bytes")
	}
	if _, err := HashPassword(strings.Repeat("a", MaxPasswordLength)); err != nil {
		t.Fatalf("maximum length password should hash: %v", err)
	}
	hash, err := HashPassword("Correct-Horse-42!")
	if err != nil {
		t.Fatal(err)
	}
	if VerifyPassword(hash, strings.Repeat("a", MaxPasswordLength+1)) {
		t.Fatal("over-long password must not verify")
	}
}

func TestVerifyPasswordRejectsMalformedHashes(t *testing.T) {
	malformed := []string{
		"$argon2id$v=19$m=4294967295,t=3,p=2$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=1024,t=3,p=2$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=65536,t=0,p=0$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=65536,t=3,p=2$c2FsdHNhbHQ$aGFzaA",
		"$argon2id$v=19$m=abc,t=3,p=2$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=65536,t=99,p=2$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=65536,t=3,p=99$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
	}
	for _, encoded := range malformed {
		if VerifyPassword(encoded, "password-12345") {
			t.Fatalf("malformed hash must be rejected: %s", encoded)
		}
	}
}
