package crypto_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/dockfin/dockfin/internal/crypto"
)

type failAfterReader struct {
	data []byte
	err  error
}

func (r *failAfterReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// A read error exactly at a chunk boundary must fail encryption, not
// seal a truncated backup as complete.
func TestEncryptStreamReadErrorAtChunkBoundary(t *testing.T) {
	box, err := crypto.NewBox("this-is-a-32-byte-test-master-key!")
	if err != nil {
		t.Fatal(err)
	}
	src := &failAfterReader{data: bytes.Repeat([]byte("a"), 64*1024), err: errors.New("disk died")}
	var out bytes.Buffer
	if err := box.EncryptStream(&out, src, "aad"); err == nil {
		t.Fatal("EncryptStream swallowed read error at chunk boundary")
	}
	// Clean EOF at the same boundary still works and round-trips.
	plain := bytes.Repeat([]byte("b"), 64*1024)
	enc, err := box.EncryptBytesStream(plain, "aad")
	if err != nil {
		t.Fatal(err)
	}
	var dec bytes.Buffer
	if err := box.DecryptStream(&dec, bytes.NewReader(enc), "aad"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dec.Bytes(), plain) {
		t.Fatal("round trip mismatch")
	}
	_ = io.EOF
}
