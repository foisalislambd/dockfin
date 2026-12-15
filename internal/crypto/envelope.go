package crypto

// Envelope v2 + key rotation + AAD.
//
// Stored-secret format history:
//   - legacy (pre-2.4): base64(nonce || AES-256-GCM(SHA-256(masterKey)))
//     with no AAD and no version marker.
//   - v2: "v2:" + base64(nonce || AES-256-GCM(HKDF-SHA256(masterKey,
//     info="dockfin-box-v2"))), optionally bound to an AAD context string
//     (e.g. "s3-storage:<id>:secret-key") so a database writer cannot swap
//     ciphertexts between fields/resources.
//
// Encrypt/EncryptString always write v2 (empty AAD), so every secret
// migrates on its next write. Decrypt accepts legacy and v2. A Box may
// carry decrypt-only old master keys (DOCKFIN_MASTER_KEY_OLD) so the
// master key can be rotated: deploy with new key + old key, secrets
// re-encrypt lazily on write (or via ReencryptString), then drop the old
// key once nothing needs it (NeedsReencrypt reports legacy/old-key
// ciphertexts).
//
// DecryptAAD accepts legacy ciphertexts (they predate AAD) but a v2
// ciphertext only decrypts under the exact AAD it was sealed with.
// Callers must therefore switch encrypt+decrypt of a field to the AAD
// variants together; mixing EncryptString with DecryptAAD(non-empty)
// fails closed, which is intentional.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const v2Prefix = "v2:"

// ErrWrongKey is returned (wrapped) when a ciphertext/backup was sealed
// under a master key this Box does not hold (neither current nor old).
var ErrWrongKey = errors.New("ciphertext was sealed under a different master key")

type keySet struct {
	v2     cipher.AEAD // HKDF-derived
	legacy cipher.AEAD // SHA-256(masterKey), pre-v2 format
	id     [8]byte     // fingerprint of the v2 key, for stream headers
}

func deriveKeySet(masterKey string) (keySet, error) {
	if len(masterKey) < MinMasterKeyLen {
		return keySet{}, fmt.Errorf("master key must be at least %d characters", MinMasterKeyLen)
	}
	v2Key, err := hkdf.Key(sha256.New, []byte(masterKey), nil, "dockfin-box-v2", 32)
	if err != nil {
		return keySet{}, err
	}
	v2Block, err := aes.NewCipher(v2Key)
	if err != nil {
		return keySet{}, err
	}
	v2GCM, err := cipher.NewGCM(v2Block)
	if err != nil {
		return keySet{}, err
	}
	sum := sha256.Sum256([]byte(masterKey))
	legacyBlock, err := aes.NewCipher(sum[:])
	if err != nil {
		return keySet{}, err
	}
	legacyGCM, err := cipher.NewGCM(legacyBlock)
	if err != nil {
		return keySet{}, err
	}
	idSum := sha256.Sum256(append([]byte("dockfin-key-id-v2:"), v2Key...))
	ks := keySet{v2: v2GCM, legacy: legacyGCM}
	copy(ks.id[:], idSum[:8])
	return ks, nil
}

// NewBoxWithOldKeys builds a Box that encrypts under masterKey and also
// decrypts ciphertexts sealed under any of oldMasterKeys (rotation).
// Empty old keys are ignored; duplicates of the current key are harmless.
func NewBoxWithOldKeys(masterKey string, oldMasterKeys ...string) (*Box, error) {
	cur, err := deriveKeySet(masterKey)
	if err != nil {
		return nil, err
	}
	box := &Box{cur: cur, gcm: cur.legacy}
	for _, old := range oldMasterKeys {
		if strings.TrimSpace(old) == "" {
			continue
		}
		ks, err := deriveKeySet(old)
		if err != nil {
			return nil, fmt.Errorf("old master key: %w", err)
		}
		box.olds = append(box.olds, ks)
	}
	return box, nil
}

func (b *Box) allKeys() []keySet {
	if len(b.olds) == 0 {
		return []keySet{b.cur}
	}
	out := make([]keySet, 0, len(b.olds)+1)
	out = append(out, b.cur)
	return append(out, b.olds...)
}

// EncryptAAD seals plaintext as v2 bound to aad (may be empty).
func (b *Box) EncryptAAD(plaintext []byte, aad string) (string, error) {
	nonce := make([]byte, b.cur.v2.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	out := b.cur.v2.Seal(nonce, nonce, plaintext, []byte(aad))
	return v2Prefix + base64.RawStdEncoding.EncodeToString(out), nil
}

// EncryptStringAAD is EncryptAAD for strings.
func (b *Box) EncryptStringAAD(s, aad string) (string, error) {
	return b.EncryptAAD([]byte(s), aad)
}

// DecryptAAD opens a v2 ciphertext sealed with aad, or a legacy
// ciphertext (which has no AAD binding). It tries the current key first,
// then decrypt-only old keys.
func (b *Box) DecryptAAD(ciphertext, aad string) ([]byte, error) {
	plain, _, err := b.decryptAny(ciphertext, aad)
	return plain, err
}

// DecryptStringAAD is DecryptAAD for strings.
func (b *Box) DecryptStringAAD(s, aad string) (string, error) {
	plain, err := b.DecryptAAD(s, aad)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// decryptAny returns plaintext and whether the current key (v2) opened it.
func (b *Box) decryptAny(ciphertext, aad string) ([]byte, bool, error) {
	ct := strings.TrimSpace(ciphertext)
	if strings.HasPrefix(ct, v2Prefix) {
		raw, err := base64.RawStdEncoding.DecodeString(ct[len(v2Prefix):])
		if err != nil {
			return nil, false, fmt.Errorf("ciphertext is not valid base64")
		}
		for i, ks := range b.allKeys() {
			ns := ks.v2.NonceSize()
			if len(raw) < ns+ks.v2.Overhead() {
				return nil, false, fmt.Errorf("ciphertext too short")
			}
			if plain, err := ks.v2.Open(nil, raw[:ns], raw[ns:], []byte(aad)); err == nil {
				return plain, i == 0, nil
			}
		}
		return nil, false, fmt.Errorf("ciphertext authentication failed: %w", ErrWrongKey)
	}
	// Legacy format: no version marker, no AAD.
	raw, err := base64.RawStdEncoding.DecodeString(ct)
	if err != nil {
		return nil, false, fmt.Errorf("ciphertext is not valid base64")
	}
	for _, ks := range b.allKeys() {
		ns := ks.legacy.NonceSize()
		if len(raw) < ns+ks.legacy.Overhead() {
			return nil, false, fmt.Errorf("ciphertext too short")
		}
		if plain, err := ks.legacy.Open(nil, raw[:ns], raw[ns:], nil); err == nil {
			return plain, false, nil
		}
	}
	return nil, false, fmt.Errorf("ciphertext authentication failed: %w", ErrWrongKey)
}

// NeedsReencrypt reports whether ciphertext is legacy format or sealed
// under an old key (i.e. it would not survive dropping the old keys).
// Undecryptable ciphertext also reports true so rotation tooling surfaces
// it instead of silently keeping it.
func (b *Box) NeedsReencrypt(ciphertext, aad string) bool {
	_, current, err := b.decryptAny(ciphertext, aad)
	return err != nil || !current
}

// ReencryptString decrypts with any held key and re-seals under the
// current key with aad. Used by lazy rotation on read and by operator
// re-encryption tooling.
func (b *Box) ReencryptString(ciphertext, aad string) (string, error) {
	plain, err := b.DecryptAAD(ciphertext, aad)
	if err != nil {
		return "", err
	}
	return b.EncryptAAD(plain, aad)
}

// KeyID returns the current key fingerprint stored in stream headers.
func (b *Box) KeyID() [8]byte { return b.cur.id }

func (b *Box) keyByID(id [8]byte) (keySet, bool) {
	for _, ks := range b.allKeys() {
		if ks.id == id {
			return ks, true
		}
	}
	return keySet{}, false
}
