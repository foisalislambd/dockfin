package crypto

// Streaming authenticated encryption for large files (backups).
//
// Format v1 ("DFBK"):
//   header: magic "DFBK" | version 0x01 | keyID[8] | noncePrefix[8] |
//           wrappedKeyLen uint16 BE | wrappedKey
//           wrappedKey = nonce[12] || AES-256-GCM(box v2 key,
//                        AAD="dockfin-backup-keywrap-v1:"+aad) of a random
//                        per-file 32-byte data key.
//   frames: len uint32 BE | ciphertext
//           plaintext chunk <= 64 KiB, AES-256-GCM(dataKey),
//           nonce = noncePrefix || counter uint32 BE,
//           AAD = header || aad || counter uint64 BE || lastFlag byte.
//           The final frame has lastFlag=1 (an empty final frame is
//           written for empty/exact-multiple inputs), so truncation,
//           reordering, and trailing garbage all fail authentication.
//
// DecryptStream writes plaintext as frames verify; callers restoring
// from it must decrypt to a temp file first and only start the restore
// after DecryptStream returns nil, so a wrong key or tampered backup
// never produces a partial restore. A header naming an unknown keyID
// fails immediately with ErrWrongKey before any plaintext is written.

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
)

const (
	streamMagic     = "DFBK"
	streamVersion   = 0x01
	streamChunkSize = 64 * 1024
	// magic4 + ver1 + keyID8 + noncePrefix8 + wrappedLen2
	streamHeaderFixed = 4 + 1 + 8 + 8 + 2
	maxWrappedKeyLen  = 256
)

// IsEncryptedStream reports whether prefix (first >=4 bytes of a file)
// carries the backup-encryption magic. Legacy plaintext backups do not.
func IsEncryptedStream(prefix []byte) bool {
	return len(prefix) >= len(streamMagic) && string(prefix[:len(streamMagic)]) == streamMagic
}

// EncryptStream encrypts src to dst in bounded memory.
func (b *Box) EncryptStream(dst io.Writer, src io.Reader, aad string) error {
	dataKey := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, dataKey); err != nil {
		return err
	}
	wrapNonce := make([]byte, b.cur.v2.NonceSize())
	if _, err := io.ReadFull(rand.Reader, wrapNonce); err != nil {
		return err
	}
	wrapped := b.cur.v2.Seal(wrapNonce, wrapNonce, dataKey,
		[]byte("dockfin-backup-keywrap-v1:"+aad))
	noncePrefix := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, noncePrefix); err != nil {
		return err
	}
	header := make([]byte, 0, streamHeaderFixed+len(wrapped))
	header = append(header, streamMagic...)
	header = append(header, streamVersion)
	header = append(header, b.cur.id[:]...)
	header = append(header, noncePrefix...)
	var wl [2]byte
	binary.BigEndian.PutUint16(wl[:], uint16(len(wrapped)))
	header = append(header, wl[:]...)
	header = append(header, wrapped...)
	if _, err := dst.Write(header); err != nil {
		return err
	}

	block, err := aes.NewCipher(dataKey)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}

	br := bufio.NewReaderSize(src, streamChunkSize)
	buf := make([]byte, streamChunkSize)
	var counter uint32
	for {
		n, readErr := io.ReadFull(br, buf)
		if readErr != nil && readErr != io.ErrUnexpectedEOF && readErr != io.EOF {
			return readErr
		}
		// Last frame iff the reader is exhausted after this chunk.
		last := readErr != nil
		if !last {
			if _, err := br.Peek(1); err != nil {
				if err != io.EOF && err != bufio.ErrBufferFull {
					// A read error here must not seal a truncated
					// backup as if it were complete.
					return err
				}
				last = true
			}
		}
		nonce := make([]byte, 0, 12)
		nonce = append(nonce, noncePrefix...)
		var cb [4]byte
		binary.BigEndian.PutUint32(cb[:], counter)
		nonce = append(nonce, cb[:]...)
		ct := gcm.Seal(nil, nonce, buf[:n], streamAAD(header, aad, counter, last))
		var fl [4]byte
		binary.BigEndian.PutUint32(fl[:], uint32(len(ct)))
		if _, err := dst.Write(fl[:]); err != nil {
			return err
		}
		if _, err := dst.Write(ct); err != nil {
			return err
		}
		counter++
		if last {
			return nil
		}
		if counter == 0 { // uint32 wrap: nonce reuse; ~256 TiB, refuse.
			return fmt.Errorf("backup too large to encrypt safely")
		}
	}
}

func streamAAD(header []byte, aad string, counter uint32, last bool) []byte {
	out := make([]byte, 0, len(header)+len(aad)+9)
	out = append(out, header...)
	out = append(out, aad...)
	var cb [8]byte
	binary.BigEndian.PutUint64(cb[:], uint64(counter))
	out = append(out, cb[:]...)
	if last {
		out = append(out, 1)
	} else {
		out = append(out, 0)
	}
	return out
}

// DecryptStream decrypts a stream produced by EncryptStream. It accepts
// streams sealed under the current or any old master key.
func (b *Box) DecryptStream(dst io.Writer, src io.Reader, aad string) error {
	br := bufio.NewReaderSize(src, streamChunkSize)
	fixed := make([]byte, streamHeaderFixed)
	if _, err := io.ReadFull(br, fixed); err != nil {
		return fmt.Errorf("encrypted backup header truncated: %w", err)
	}
	if !IsEncryptedStream(fixed) {
		return fmt.Errorf("not an encrypted backup (missing %s header)", streamMagic)
	}
	if fixed[4] != streamVersion {
		return fmt.Errorf("unsupported encrypted backup version %d", fixed[4])
	}
	var keyID [8]byte
	copy(keyID[:], fixed[5:13])
	noncePrefix := fixed[13:21]
	wrappedLen := int(binary.BigEndian.Uint16(fixed[21:23]))
	if wrappedLen < 12+16 || wrappedLen > maxWrappedKeyLen {
		return fmt.Errorf("encrypted backup header corrupt (wrapped key length)")
	}
	wrapped := make([]byte, wrappedLen)
	if _, err := io.ReadFull(br, wrapped); err != nil {
		return fmt.Errorf("encrypted backup header truncated: %w", err)
	}
	header := append(append([]byte{}, fixed...), wrapped...)

	ks, ok := b.keyByID(keyID)
	if !ok {
		return fmt.Errorf("encrypted backup: %w (restore with the master key that created it, or set it as the old key)", ErrWrongKey)
	}
	ns := ks.v2.NonceSize()
	dataKey, err := ks.v2.Open(nil, wrapped[:ns], wrapped[ns:],
		[]byte("dockfin-backup-keywrap-v1:"+aad))
	if err != nil {
		return fmt.Errorf("encrypted backup key unwrap failed (wrong key or tampered header): %w", ErrWrongKey)
	}
	if len(dataKey) != 32 {
		return fmt.Errorf("encrypted backup header corrupt (data key length)")
	}
	block, err := aes.NewCipher(dataKey)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}

	var counter uint32
	for {
		var fl [4]byte
		if _, err := io.ReadFull(br, fl[:]); err != nil {
			// EOF before a last-flagged frame = truncated backup.
			return fmt.Errorf("encrypted backup truncated before final chunk")
		}
		frameLen := int(binary.BigEndian.Uint32(fl[:]))
		if frameLen < gcm.Overhead() || frameLen > streamChunkSize+gcm.Overhead() {
			return fmt.Errorf("encrypted backup corrupt (frame length %d)", frameLen)
		}
		ct := make([]byte, frameLen)
		if _, err := io.ReadFull(br, ct); err != nil {
			return fmt.Errorf("encrypted backup truncated in chunk %d", counter)
		}
		nonce := make([]byte, 0, 12)
		nonce = append(nonce, noncePrefix...)
		var cb [4]byte
		binary.BigEndian.PutUint32(cb[:], counter)
		nonce = append(nonce, cb[:]...)
		// Try last=0 then last=1; exactly one can authenticate.
		plain, err := gcm.Open(nil, nonce, ct, streamAAD(header, aad, counter, false))
		last := false
		if err != nil {
			plain, err = gcm.Open(nil, nonce, ct, streamAAD(header, aad, counter, true))
			last = true
		}
		if err != nil {
			return fmt.Errorf("encrypted backup authentication failed at chunk %d (tampered or wrong key)", counter)
		}
		if _, err := dst.Write(plain); err != nil {
			return err
		}
		counter++
		if last {
			// Nothing may follow the final frame.
			if _, err := br.ReadByte(); err != io.EOF {
				if err == nil {
					return fmt.Errorf("encrypted backup has trailing data after final chunk")
				}
				return err
			}
			return nil
		}
	}
}

// EncryptBytesStream is a small helper for tests/callers with in-memory data.
func (b *Box) EncryptBytesStream(plain []byte, aad string) ([]byte, error) {
	var buf bytes.Buffer
	if err := b.EncryptStream(&buf, bytes.NewReader(plain), aad); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
