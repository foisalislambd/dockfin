package crypto_test

import (
	"testing"

	"github.com/dockfin/dockfin/internal/crypto"
)

func TestBoxRoundTrip(t *testing.T) {
	box, err := crypto.NewBox("this-is-a-32-byte-test-master-key!")
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.EncryptString("super-secret")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := box.DecryptString(enc)
	if err != nil {
		t.Fatal(err)
	}
	if plain != "super-secret" {
		t.Fatalf("got %q", plain)
	}
}

func TestPasswordHash(t *testing.T) {
	hash, err := crypto.HashPassword("password123")
	if err != nil {
		t.Fatal(err)
	}
	if !crypto.VerifyPassword(hash, "password123") {
		t.Fatal("verify failed")
	}
	if crypto.VerifyPassword(hash, "wrong") {
		t.Fatal("should not verify")
	}
}

func TestBoxRejectsShortKeyAndTampering(t *testing.T) {
	if _, err := crypto.NewBox("short"); err == nil {
		t.Fatal("short master key accepted")
	}
	if _, err := crypto.NewBox(""); err == nil {
		t.Fatal("empty master key accepted")
	}
	box, err := crypto.NewBox("this-is-a-32-byte-test-master-key!")
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.EncryptString("super-secret")
	if err != nil {
		t.Fatal(err)
	}
	// No plaintext fallback: the plaintext itself, garbage, and a
	// truncated ciphertext must all fail.
	for _, bad := range []string{"super-secret", "", "!!!not-base64!!!", enc[:len(enc)-4]} {
		if _, err := box.DecryptString(bad); err == nil {
			t.Fatalf("DecryptString(%q) succeeded", bad)
		}
	}
	// Flip one ciphertext character.
	b := []byte(enc)
	if b[len(b)-2] == 'A' {
		b[len(b)-2] = 'B'
	} else {
		b[len(b)-2] = 'A'
	}
	if _, err := box.DecryptString(string(b)); err == nil {
		t.Fatal("tampered ciphertext decrypted")
	}
	other, err := crypto.NewBox("another-32-byte-master-key-value!!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.DecryptString(enc); err == nil {
		t.Fatal("ciphertext decrypted under wrong master key")
	}
	// Fresh nonce per message: same plaintext, different ciphertext.
	enc2, err := box.EncryptString("super-secret")
	if err != nil {
		t.Fatal(err)
	}
	if enc == enc2 {
		t.Fatal("identical ciphertexts: nonce reuse")
	}
}

func TestVerifyPasswordRejectsHostileParams(t *testing.T) {
	salt := "c2FsdHNhbHRzYWx0c2FsdA"                     // 16 bytes
	hash := "aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGFzaA" // 32 bytes
	for _, encoded := range []string{
		"$argon2id$v=19$m=4294967295,t=1,p=4$" + salt + "$" + hash, // ~4 TiB
		"$argon2id$v=19$m=65536,t=4294967295,p=4$" + salt + "$" + hash,
		"$argon2id$v=19$m=65536,t=1,p=0$" + salt + "$" + hash,
		"$argon2id$v=19$m=65536,t=1,p=255$" + salt + "$" + hash,
		"$argon2id$v=19$m=-1,t=1,p=4$" + salt + "$" + hash,
		"$argon2id$v=19$m=65536,t=1,p=4$$" + hash,      // empty salt
		"$argon2id$v=19$m=65536,t=1,p=4$" + salt + "$", // empty hash (used to panic)
		"$argon2id$v=16$m=65536,t=1,p=4$" + salt + "$" + hash,
		"$argon2i$v=19$m=65536,t=1,p=4$" + salt + "$" + hash,
		"not-a-hash",
		"",
	} {
		if crypto.VerifyPassword(encoded, "password123") {
			t.Fatalf("hostile hash verified: %q", encoded)
		}
	}
	if _, err := crypto.HashPassword(""); err == nil {
		t.Fatal("empty password hashed")
	}
}

func TestRandomTokenRejectsBadLength(t *testing.T) {
	for _, n := range []int{0, -1, -32} {
		if tok, err := crypto.RandomToken(n); err == nil || tok != "" {
			t.Fatalf("RandomToken(%d) = %q, %v", n, tok, err)
		}
	}
	tok, err := crypto.RandomToken(32)
	if err != nil || len(tok) < 40 {
		t.Fatalf("RandomToken(32) = %q, %v", tok, err)
	}
}
