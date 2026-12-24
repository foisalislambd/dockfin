package crypto

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Box encrypts/decrypts secrets with AES-256-GCM using a master key.
//
// New ciphertexts use the v2 envelope (envelope.go): HKDF-derived key,
// "v2:" prefix, optional AAD binding, decrypt-only old keys for master
// key rotation. Legacy ciphertexts (base64 nonce||ct under
// SHA-256(masterKey)) still decrypt and migrate on next write. There is
// no plaintext fallback.
//
// Key derivation assumes the master key is a high-entropy secret of at
// least 32 bytes (config.Load enforces length and rejects known
// placeholders; install.sh generates 48 random base64 characters). It
// is not a password KDF: a human-chosen passphrase must never be used
// directly.
type Box struct {
	cur  keySet
	olds []keySet // decrypt-only, for master-key rotation
	// gcm is the legacy-format AEAD of the current key, kept for the
	// stream key-wrap fallback path. New code uses cur/olds via
	// envelope.go.
	gcm cipher.AEAD
}

// MinMasterKeyLen is the shortest master key NewBox accepts.
const MinMasterKeyLen = 32

func NewBox(masterKey string) (*Box, error) {
	return NewBoxWithOldKeys(masterKey)
}

// Encrypt seals plaintext in v2 envelope format (see envelope.go).
func (b *Box) Encrypt(plaintext []byte) (string, error) {
	return b.EncryptAAD(plaintext, "")
}

// Decrypt opens v2 and legacy ciphertexts (current or old keys).
// It never returns partial plaintext and does not distinguish tampering
// from a wrong master key beyond wrapping ErrWrongKey.
func (b *Box) Decrypt(ciphertext string) ([]byte, error) {
	return b.DecryptAAD(ciphertext, "")
}

func (b *Box) EncryptString(s string) (string, error) { return b.Encrypt([]byte(s)) }

func (b *Box) DecryptString(s string) (string, error) {
	plain, err := b.Decrypt(s)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

const (
	argonTime    = 1
	argonMemory  = 64 * 1024
	argonThreads = 4
	argonKeyLen  = 32
	saltLen      = 16
)

// Bounds for parameters accepted from a stored password hash. The stored
// string is database content; without bounds a tampered or imported row
// (m=4294967295, p=0, empty salt/hash) would make VerifyPassword try to
// allocate gigabytes or panic inside argon2 on the login path.
const (
	maxArgonMemory  = 256 * 1024 // KiB
	maxArgonTime    = 10
	maxArgonThreads = 16
	minSaltLen      = 8
	maxSaltLen      = 64
	minHashLen      = 16
	maxHashLen      = 64
)

// argonSem bounds concurrent Argon2 work: each hash/verify allocates
// 64 MiB and spawns 4 lanes, and the auth endpoints are reachable
// unauthenticated, so unbounded concurrency is a memory DoS. Excess
// callers queue (bounded by HTTP timeouts/rate limits) instead of
// allocating.
var argonSem = make(chan struct{}, 4)

const maxPasswordLen = 1024

func HashPassword(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("password must not be empty")
	}
	if len(password) > maxPasswordLen {
		return "", fmt.Errorf("password too long")
	}
	argonSem <- struct{}{}
	defer func() { <-argonSem }()
	salt := make([]byte, saltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

func VerifyPassword(encoded, password string) bool {
	if len(password) > maxPasswordLen {
		return false
	}
	// $argon2id$v=19$m=65536,t=1,p=4$salt$hash
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	memory, time, threads, ok := parseArgonParams(parts[3])
	if !ok {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < minSaltLen || len(salt) > maxSaltLen {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) < minHashLen || len(want) > maxHashLen {
		return false
	}
	argonSem <- struct{}{}
	got := argon2.IDKey([]byte(password), salt, time, memory, threads, uint32(len(want)))
	<-argonSem
	return subtle.ConstantTimeCompare(got, want) == 1
}

// parseArgonParams strictly parses "m=<KiB>,t=<passes>,p=<lanes>" and
// rejects out-of-range values instead of letting fmt.Sscanf wrap them
// (m=-1 used to become ~4 TiB of requested memory).
func parseArgonParams(s string) (memory, time uint32, threads uint8, ok bool) {
	fields := strings.Split(s, ",")
	if len(fields) != 3 {
		return 0, 0, 0, false
	}
	parse := func(field, prefix string, min, max uint64) (uint64, bool) {
		if !strings.HasPrefix(field, prefix) {
			return 0, false
		}
		n, err := strconv.ParseUint(field[len(prefix):], 10, 32)
		if err != nil || n < min || n > max {
			return 0, false
		}
		return n, true
	}
	m, ok1 := parse(fields[0], "m=", 8*1024, maxArgonMemory)
	t, ok2 := parse(fields[1], "t=", 1, maxArgonTime)
	p, ok3 := parse(fields[2], "p=", 1, maxArgonThreads)
	if !ok1 || !ok2 || !ok3 {
		return 0, 0, 0, false
	}
	return uint32(m), uint32(t), uint8(p), true
}

// RandomToken returns n random bytes as unpadded base64url. n must be
// positive: a zero or negative length used to yield an empty token (or a
// panic), which must never be usable as a session or webhook secret.
func RandomToken(n int) (string, error) {
	if n < 1 || n > 4096 {
		return "", fmt.Errorf("token length %d out of range", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
