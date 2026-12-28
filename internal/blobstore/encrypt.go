package blobstore

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
)

// Keys gives Encrypted its keys: an enterprise's own DEKs
// (docs/design/customer-kms.md §3.2).
type Keys interface {
	// BlobKey is the DEK for a new blob in ctx's scope, and its id; ok
	// false when the scope's enterprise has no key of its own, and the blob
	// is stored as it is.
	BlobKey(ctx context.Context) (id uuid.UUID, key []byte, ok bool, err error)
	// BlobKeyByID is DEK id.
	BlobKeyByID(ctx context.Context, id uuid.UUID) ([]byte, error)
}

// The format: a header, then chunks of up to encChunk bytes of plaintext,
// each sealed with AES-256-GCM under a key derived from the DEK and the
// header's salt. A chunk's nonce is its number and whether it is the last,
// and its associated data is the header and the blob's key, so a blob
// moved to another key, or cut short, reordered or spliced, doesn't open.
const (
	encMagic   = "HGE1"
	encVersion = 1
	encSalt    = 32
	encHeader  = len(encMagic) + 1 + 16 + encSalt
	encChunk   = 64 << 10
	encTag     = 16
)

// ErrCorrupt is a blob that doesn't open: changed, cut short, or under
// another key.
var ErrCorrupt = errors.New("blobstore: an encrypted blob doesn't open")

// EncryptedSize is how many bytes a blob of size takes encrypted.
func EncryptedSize(size int64) int64 {
	chunks := max(1, (size+encChunk-1)/encChunk)
	return int64(encHeader) + size + chunks*encTag
}

// Encrypted keeps blobs encrypted under the keys k gives, in s. A blob
// stored without a key (before its enterprise had one, or one that has
// none) is read as it is. It isn't a Direct store, whatever s is: a
// client can't decrypt what it would fetch.
type Encrypted struct {
	s Store
	k Keys
}

// NewEncrypted is s, encrypting with k.
func NewEncrypted(s Store, k Keys) *Encrypted { return &Encrypted{s: s, k: k} }

// Unwrap is the store underneath.
func (e *Encrypted) Unwrap() Store { return e.s }

// Name implements Store.
func (e *Encrypted) Name() string { return e.s.Name() }

// Delete implements Store.
func (e *Encrypted) Delete(ctx context.Context, key string) error { return e.s.Delete(ctx, key) }

func chunkAEAD(dek, salt []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, dek, salt, "hagane blob v1", 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func chunkNonce(i uint64, last bool) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n, i)
	if last {
		n[11] = 1
	}
	return n
}

// Put implements Store.
func (e *Encrypted) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	id, dek, ok, err := e.k.BlobKey(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return e.s.Put(ctx, key, r, size)
	}
	if size < 0 {
		return fmt.Errorf("blobstore: %s: can't put %d bytes", key, size)
	}
	hdr := make([]byte, 0, encHeader)
	hdr = append(hdr, encMagic...)
	hdr = append(hdr, encVersion)
	hdr = append(hdr, id[:]...)
	salt := make([]byte, encSalt)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	hdr = append(hdr, salt...)
	aead, err := chunkAEAD(dek, salt)
	if err != nil {
		return err
	}
	return e.s.Put(ctx, key, &encReader{src: r, aead: aead, aad: append(bytes.Clone(hdr), key...), out: hdr,
		left: size, buf: make([]byte, encChunk)}, EncryptedSize(size))
}

// encReader is src's size bytes, encrypted, after the header.
type encReader struct {
	src  io.Reader
	aead cipher.AEAD
	aad  []byte
	out  []byte
	buf  []byte
	left int64
	i    uint64
	done bool
}

func (r *encReader) Read(p []byte) (int, error) {
	for len(r.out) == 0 {
		if r.done {
			return 0, io.EOF
		}
		n := min(int64(encChunk), r.left)
		if _, err := io.ReadFull(r.src, r.buf[:n]); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		r.left -= n
		last := r.left == 0
		if last {
			// Nothing may follow what was promised.
			var one [1]byte
			switch m, err := io.ReadFull(r.src, one[:]); {
			case m > 0:
				return 0, errors.New("blobstore: more bytes than promised")
			case !errors.Is(err, io.EOF):
				return 0, err
			}
		}
		r.out = r.aead.Seal(r.out[:0], chunkNonce(r.i, last), r.buf[:n], r.aad)
		r.i++
		r.done = last
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

// Get implements Store.
func (e *Encrypted) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := e.s.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(rc, encChunk+encTag)
	head, err := br.Peek(len(encMagic))
	if err != nil || string(head) != encMagic {
		// Stored as it is (or shorter than the magic).
		return readCloser{br, rc}, nil
	}
	hdr := make([]byte, encHeader)
	if _, err := io.ReadFull(br, hdr); err != nil || hdr[len(encMagic)] != encVersion {
		_ = rc.Close()
		return nil, ErrCorrupt
	}
	id, _ := uuid.FromBytes(hdr[len(encMagic)+1 : len(encMagic)+17])
	dek, err := e.k.BlobKeyByID(ctx, id)
	if err != nil {
		_ = rc.Close()
		return nil, err
	}
	aead, err := chunkAEAD(dek, hdr[len(encMagic)+17:])
	if err != nil {
		_ = rc.Close()
		return nil, err
	}
	return &decReader{src: br, c: rc, aead: aead, aad: append(hdr, key...), buf: make([]byte, encChunk+encTag)}, nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

// decReader is what encReader wrote, decrypted chunk by chunk.
type decReader struct {
	src  *bufio.Reader
	c    io.Closer
	aead cipher.AEAD
	aad  []byte
	buf  []byte
	out  []byte
	i    uint64
	done bool
	err  error
}

func (r *decReader) Read(p []byte) (int, error) {
	for len(r.out) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		if r.done {
			return 0, io.EOF
		}
		n, err := io.ReadFull(r.src, r.buf)
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			return 0, err
		}
		last := err != nil
		if !last {
			if _, perr := r.src.Peek(1); errors.Is(perr, io.EOF) {
				last = true
			} else if perr != nil {
				return 0, perr
			}
		}
		pt, oerr := r.aead.Open(r.buf[:0], chunkNonce(r.i, last), r.buf[:n], r.aad)
		if oerr != nil {
			r.err = ErrCorrupt
			return 0, r.err
		}
		r.out, r.done = pt, last
		r.i++
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

func (r *decReader) Close() error { return r.c.Close() }
