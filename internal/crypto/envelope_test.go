package crypto_test

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/crypto"
)

const (
	keyA = "this-is-a-32-byte-test-master-key!"
	keyB = "another-32-byte-master-key-value!!"
)

// legacyEncrypt reproduces the pre-v2 format independently.
func legacyEncrypt(t *testing.T, masterKey, plain string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(masterKey))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		t.Fatal(err)
	}
	return base64.RawStdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil))
}

func TestV2EnvelopeAndLegacyDecrypt(t *testing.T) {
	box, err := crypto.NewBox(keyA)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.EncryptString("super-secret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "v2:") {
		t.Fatalf("new ciphertext not v2: %q", enc)
	}
	if plain, err := box.DecryptString(enc); err != nil || plain != "super-secret" {
		t.Fatalf("v2 round trip: %q %v", plain, err)
	}
	if box.NeedsReencrypt(enc, "") {
		t.Fatal("fresh v2 ciphertext flagged for re-encrypt")
	}
	legacy := legacyEncrypt(t, keyA, "old-secret")
	if plain, err := box.DecryptString(legacy); err != nil || plain != "old-secret" {
		t.Fatalf("legacy decrypt: %q %v", plain, err)
	}
	if !box.NeedsReencrypt(legacy, "") {
		t.Fatal("legacy ciphertext not flagged for re-encrypt")
	}
	fresh, err := box.ReencryptString(legacy, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(fresh, "v2:") || box.NeedsReencrypt(fresh, "") {
		t.Fatalf("re-encrypted not current v2: %q", fresh)
	}
	if plain, _ := box.DecryptString(fresh); plain != "old-secret" {
		t.Fatalf("re-encrypted plaintext %q", plain)
	}
}

func TestAADBinding(t *testing.T) {
	box, _ := crypto.NewBox(keyA)
	enc, err := box.EncryptStringAAD("token", "s3-storage:123:secret-key")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := box.DecryptStringAAD(enc, "s3-storage:123:secret-key"); err != nil || plain != "token" {
		t.Fatalf("aad round trip: %q %v", plain, err)
	}
	// Field swap: same ciphertext under another field/resource must fail.
	for _, aad := range []string{"s3-storage:123:access-key", "s3-storage:999:secret-key", ""} {
		if _, err := box.DecryptStringAAD(enc, aad); err == nil {
			t.Fatalf("ciphertext decrypted under wrong AAD %q", aad)
		}
	}
	// Legacy ciphertexts (pre-AAD) still decrypt via the AAD API so a
	// field can switch encrypt+decrypt together and migrate on write.
	legacy := legacyEncrypt(t, keyA, "old")
	if plain, err := box.DecryptStringAAD(legacy, "s3-storage:123:secret-key"); err != nil || plain != "old" {
		t.Fatalf("legacy via aad api: %q %v", plain, err)
	}
}

func TestKeyRotationOldKeys(t *testing.T) {
	oldBox, _ := crypto.NewBox(keyA)
	encV2, _ := oldBox.EncryptString("rotate-me")
	encLegacy := legacyEncrypt(t, keyA, "rotate-legacy")

	// New key only: cannot read old ciphertexts.
	newOnly, _ := crypto.NewBox(keyB)
	if _, err := newOnly.DecryptString(encV2); !errors.Is(err, crypto.ErrWrongKey) {
		t.Fatalf("expected ErrWrongKey, got %v", err)
	}
	// New + old (decrypt-only): reads both, writes under new key only.
	rotating, err := crypto.NewBoxWithOldKeys(keyB, keyA)
	if err != nil {
		t.Fatal(err)
	}
	for _, enc := range []string{encV2, encLegacy} {
		if !rotating.NeedsReencrypt(enc, "") {
			t.Fatal("old-key ciphertext not flagged")
		}
		fresh, err := rotating.ReencryptString(enc, "")
		if err != nil {
			t.Fatal(err)
		}
		if plain, err := newOnly.DecryptString(fresh); err != nil || !strings.HasPrefix(plain, "rotate") {
			t.Fatalf("re-encrypted not readable under new key alone: %q %v", plain, err)
		}
	}
	encNew, _ := rotating.EncryptString("fresh")
	if _, err := oldBox.DecryptString(encNew); err == nil {
		t.Fatal("new ciphertext readable under old key: rotation writes leaked to old key")
	}
	if _, err := crypto.NewBoxWithOldKeys(keyB, "short"); err == nil {
		t.Fatal("short old key accepted")
	}
}

func TestStreamRoundTripTamperTruncateWrongKey(t *testing.T) {
	box, _ := crypto.NewBox(keyA)
	// ~3.5 chunks, deterministic content.
	plain := bytes.Repeat([]byte("dockfin-backup-0123456789"), 9000) // 225_000 bytes
	enc, err := box.EncryptBytesStream(plain, "dockfin-backup:database")
	if err != nil {
		t.Fatal(err)
	}
	if !crypto.IsEncryptedStream(enc) {
		t.Fatal("stream missing DFBK magic")
	}
	if bytes.Contains(enc, []byte("dockfin-backup-0123456789")) {
		t.Fatal("plaintext visible in encrypted stream")
	}
	var out bytes.Buffer
	if err := box.DecryptStream(&out, bytes.NewReader(enc), "dockfin-backup:database"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), plain) {
		t.Fatal("stream round trip mismatch")
	}
	// Wrong AAD kind must fail (cross-kind replay).
	out.Reset()
	if err := box.DecryptStream(&out, bytes.NewReader(enc), "dockfin-backup:instance"); err == nil {
		t.Fatal("stream decrypted under wrong AAD")
	}
	// Tamper in the middle.
	tampered := append([]byte{}, enc...)
	tampered[len(tampered)/2] ^= 0xff
	out.Reset()
	if err := box.DecryptStream(&out, bytes.NewReader(tampered), "dockfin-backup:database"); err == nil {
		t.Fatal("tampered stream decrypted")
	}
	// Truncation (drop final frame bytes).
	out.Reset()
	if err := box.DecryptStream(&out, bytes.NewReader(enc[:len(enc)-10]), "dockfin-backup:database"); err == nil {
		t.Fatal("truncated stream decrypted")
	}
	// Trailing garbage.
	out.Reset()
	if err := box.DecryptStream(&out, bytes.NewReader(append(append([]byte{}, enc...), 0x42)), "dockfin-backup:database"); err == nil {
		t.Fatal("stream with trailing garbage decrypted")
	}
	// Wrong key: clear ErrWrongKey, no plaintext written.
	other, _ := crypto.NewBox(keyB)
	out.Reset()
	err = other.DecryptStream(&out, bytes.NewReader(enc), "dockfin-backup:database")
	if !errors.Is(err, crypto.ErrWrongKey) {
		t.Fatalf("wrong key error = %v, want ErrWrongKey", err)
	}
	if out.Len() != 0 {
		t.Fatal("plaintext written before wrong-key failure")
	}
	// Old-key box can still decrypt (rotation), new writes use new key.
	rotating, _ := crypto.NewBoxWithOldKeys(keyB, keyA)
	out.Reset()
	if err := rotating.DecryptStream(&out, bytes.NewReader(enc), "dockfin-backup:database"); err != nil {
		t.Fatalf("old-key stream decrypt: %v", err)
	}
	if !bytes.Equal(out.Bytes(), plain) {
		t.Fatal("old-key stream mismatch")
	}
	// Empty and exact-chunk-size inputs.
	for _, size := range []int{0, 1, 64 * 1024, 128 * 1024} {
		data := bytes.Repeat([]byte("x"), size)
		e, err := box.EncryptBytesStream(data, "a")
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := box.DecryptStream(&out, bytes.NewReader(e), "a"); err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if !bytes.Equal(out.Bytes(), data) {
			t.Fatalf("size %d mismatch", size)
		}
	}
}
