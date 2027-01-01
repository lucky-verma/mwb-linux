package network

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync/atomic"
)

// PowerToys v0.103.3551, MouseWithoutBorders/App/Core/AuthenticatedStream.cs.
// Both socket roles must select the same mode before sending any bytes.
var authenticatedStream atomic.Bool

func SetAuthenticatedStream(enabled bool) { authenticatedStream.Store(enabled) }

const maxPayload = 16 * 1024

type records struct {
	aead     cipher.AEAD
	sequence uint32
	buf      [2 + maxPayload + 16]byte
	done     bool
}

// The control connection serializes writes with sendMu and has one reader.
// Clipboard connections have a single owner.
type authenticatedConn struct {
	raw        net.Conn
	send, recv records
	pending    []byte
}

func openAuthenticated(raw net.Conn, key string, client, clipboard bool) (*authenticatedConn, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("empty pairing key")
	}
	const helloSize = 4 + 2 + 32 // version marker, channel and role, random challenge
	var transcript [2 * helloSize]byte
	local, peer := transcript[:helloSize], transcript[helloSize:]
	if !client {
		local, peer = peer, local
	}
	copy(local, "MWB\x01")
	if clipboard {
		local[4] = 1
	}
	if client {
		local[5] = 1
	}
	_, _ = rand.Read(local[6:])
	if _, err := raw.Write(local); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(raw, peer); err != nil {
		return nil, err
	}
	if !bytes.Equal(local[:5], peer[:5]) || peer[5] != 1-local[5] {
		return nil, errors.New("PowerToys protocol, channel or role mismatch (authenticated_stream requires PowerToys 0.103)")
	}
	keys, err := pbkdf2.Key(sha512.New, key, transcript[:], 100000, 64)
	if err != nil {
		return nil, err
	}
	defer clear(keys)
	c := &authenticatedConn{raw: raw}
	first, second := &c.send, &c.recv
	if !client {
		first, second = second, first
	}
	for _, r := range []*records{first, second} {
		block, err := aes.NewCipher(keys[:32])
		if err != nil {
			return nil, err
		}
		r.aead, err = cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		keys = keys[32:]
	}
	// Record zero proves both endpoints have the pairing key.
	if err := c.writeRecord(nil); err != nil {
		return nil, err
	}
	data, err := c.readRecord()
	if err != nil {
		return nil, fmt.Errorf("PowerToys key confirmation: %w", err)
	}
	if len(data) != 0 {
		return nil, errors.New("expected empty confirmation")
	}
	return c, nil
}

func (r *records) nonce() ([]byte, error) {
	if r.done || r.sequence == math.MaxUint32 {
		return nil, io.ErrClosedPipe
	}
	var nonce [12]byte
	binary.BigEndian.PutUint32(nonce[8:], r.sequence)
	r.sequence++
	return nonce[:], nil
}

func (c *authenticatedConn) writeRecord(p []byte) error {
	r := &c.send
	nonce, err := r.nonce()
	if err != nil {
		return err
	}
	header := r.buf[:2]
	binary.BigEndian.PutUint16(header, uint16(len(p)))
	frame := r.aead.Seal(r.buf[2:2], nonce, p, header)
	_, err = c.raw.Write(r.buf[:2+len(frame)])
	if err != nil {
		_ = c.raw.Close()
	}
	return err
}

func (c *authenticatedConn) Write(p []byte) (int, error) {
	sent := 0
	for len(p) > 0 {
		n := min(len(p), maxPayload)
		if err := c.writeRecord(p[:n]); err != nil {
			return sent, err
		}
		sent += n
		p = p[n:]
	}
	return sent, nil
}

func (c *authenticatedConn) CompleteWriting() error {
	err := c.writeRecord(nil)
	c.send.done = true
	return err
}

func (c *authenticatedConn) readRecord() ([]byte, error) {
	r := &c.recv
	header := r.buf[:2]
	if _, err := io.ReadFull(c.raw, header); err != nil {
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(header))
	if n > maxPayload {
		return nil, errors.New("oversized PowerToys record")
	}
	frame := r.buf[2 : 2+n+r.aead.Overhead()]
	if _, err := io.ReadFull(c.raw, frame); err != nil {
		if err == io.EOF {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	nonce, err := r.nonce()
	if err != nil {
		return nil, err
	}
	return r.aead.Open(frame[:0], nonce, frame, header)
}

func (c *authenticatedConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.recv.done {
		return 0, io.EOF
	}
	if len(c.pending) == 0 {
		data, err := c.readRecord()
		if err != nil {
			_ = c.raw.Close()
			return 0, err
		}
		if len(data) == 0 {
			c.recv.done = true
			return 0, io.EOF
		}
		c.pending = data
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *authenticatedConn) ExpectEnd() error {
	var b [1]byte
	_, err := c.Read(b[:])
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("unexpected data after PowerToys clipboard payload")
}
