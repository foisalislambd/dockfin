package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"testing"

	"github.com/dockfin/dockfin/internal/crypto"
	"github.com/google/uuid"
)

const aadTestKey = "aad-wiring-test-master-key-32byte!"

// legacyEncryptAADTest reproduces the pre-v2 stored-secret format.
func legacyEncryptAADTest(t *testing.T, plain string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(aadTestKey))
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

func aadTestStore(t *testing.T) *Store {
	t.Helper()
	box, err := crypto.NewBox(aadTestKey)
	if err != nil {
		t.Fatal(err)
	}
	return &Store{Box: box}
}

// S3 credentials sealed for one field/storage must not open as another.
func TestS3CredentialAADFieldSwapRejected(t *testing.T) {
	s := aadTestStore(t)
	id, other := uuid.New(), uuid.New()
	ak, err := s.EncryptStringAAD("AKIAEXAMPLE", S3StorageAccessKeyAAD(id))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := s.DecryptStringAAD(ak, S3StorageAccessKeyAAD(id)); err != nil || plain != "AKIAEXAMPLE" {
		t.Fatalf("round trip: %q %v", plain, err)
	}
	if _, err := s.DecryptStringAAD(ak, S3StorageSecretKeyAAD(id)); err == nil {
		t.Fatal("access-key ciphertext opened as secret-key")
	}
	if _, err := s.DecryptStringAAD(ak, S3StorageAccessKeyAAD(other)); err == nil {
		t.Fatal("ciphertext opened under another storage id")
	}
}

// Env var ciphertexts are bound to resource+key+preview slot.
func TestEnvVarAADSwapRejected(t *testing.T) {
	s := aadTestStore(t)
	rid := uuid.New()
	enc, err := s.encryptStringAAD("prod-value", envVarAAD("application", rid, "API_KEY", false))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := s.decryptStringAAD(enc, envVarAAD("application", rid, "API_KEY", false)); err != nil || plain != "prod-value" {
		t.Fatalf("round trip: %q %v", plain, err)
	}
	for name, aad := range map[string]string{
		"preview slot": envVarAAD("application", rid, "API_KEY", true),
		"other key":    envVarAAD("application", rid, "OTHER", false),
		"other type":   envVarAAD("service", rid, "API_KEY", false),
		"other id":     envVarAAD("application", uuid.New(), "API_KEY", false),
	} {
		if _, err := s.decryptStringAAD(enc, aad); err == nil {
			t.Fatalf("ciphertext opened under %s AAD", name)
		}
	}
}

// Pre-AAD rows keep reading: legacy format and v2 empty-AAD alike.
func TestAADDecryptAcceptsPreAADRows(t *testing.T) {
	s := aadTestStore(t)
	aad := S3StorageSecretKeyAAD(uuid.New())
	if plain, err := s.DecryptStringAAD(legacyEncryptAADTest(t, "legacy-secret"), aad); err != nil || plain != "legacy-secret" {
		t.Fatalf("legacy decrypt via AAD path: %q %v", plain, err)
	}
	unbound, err := s.Box.EncryptString("v2-unbound")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := s.DecryptStringAAD(unbound, aad); err != nil || plain != "v2-unbound" {
		t.Fatalf("v2 empty-AAD transitional decrypt: %q %v", plain, err)
	}
}

func TestAADHelpersNilBoxFailClosed(t *testing.T) {
	s := &Store{}
	if _, err := s.EncryptStringAAD("x", "aad"); err == nil {
		t.Fatal("encrypt with nil box accepted")
	}
	if _, err := s.DecryptStringAAD("x", "aad"); err == nil {
		t.Fatal("decrypt with nil box accepted")
	}
}

// Webhook, shared-env, and server-setting secrets are bound to their
// resource/scope/field; swapping ciphertexts between rows must fail.
func TestSecretAADSwapRejected(t *testing.T) {
	s := aadTestStore(t)
	app, other := uuid.New(), uuid.New()
	enc, err := s.encryptStringAAD("hook", webhookSecretAAD("application", app))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.decryptStringAAD(enc, webhookSecretAAD("application", other)); err == nil {
		t.Fatal("webhook ciphertext opened for another app")
	}
	if _, err := s.decryptStringAAD(enc, webhookSecretAAD("service", app)); err == nil {
		t.Fatal("app webhook ciphertext opened as service webhook")
	}
	shared, err := s.encryptStringAAD("v", sharedEnvAAD("team", "API_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.decryptStringAAD(shared, sharedEnvAAD("team", "OTHER")); err == nil {
		t.Fatal("shared-env ciphertext opened under another key")
	}
	if _, err := s.decryptStringAAD(shared, sharedEnvAAD("server", "API_KEY")); err == nil {
		t.Fatal("shared-env ciphertext opened under another scope type")
	}
	stored, err := s.encryptStoredSecret(app, "sentinel_token", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := s.DecryptStoredServerSecret(app, "sentinel_token", stored); err != nil || plain != "tok" {
		t.Fatalf("server secret round trip: %q %v", plain, err)
	}
	if _, err := s.DecryptStoredServerSecret(other, "sentinel_token", stored); err == nil {
		t.Fatal("sentinel ciphertext opened for another server")
	}
	if _, err := s.DecryptStoredServerSecret(app, "cloudflare_tunnel_token", stored); err == nil {
		t.Fatal("sentinel ciphertext opened as cloudflare token")
	}
}
