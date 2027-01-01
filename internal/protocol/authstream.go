// internal/protocol/authstream.go
package protocol

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
)

// PowerToys 0.103+ (PR #52944) replaced the AES-256-CBC stream with a framed
// AES-256-GCM stream ("MWB\x01"):
//   - Both peers exchange a 38-byte hello: "MWB\x01" + channel(1) + role(1) + challenge(32).
//     channel: 0 = control/message, 1 = clipboard/file.
//     role:    1 = client (outbound dialer), 0 = server (inbound acceptor).
//   - Ordered transcript (76 bytes) = clientHello || serverHello.
//   - keys = PBKDF2-SHA512(pairingKey, transcript, 100000, 64).
//     client: sendKey=keys[0:32],  recvKey=keys[32:64].
//     server: sendKey=keys[32:64], recvKey=keys[0:32].
//   - Records: uint16BE(payloadLen) [AAD] || AES-256-GCM(nonce=uint32BE(seq) at [8:12], payload) || tag(16).
//   - Record 0 from each side is empty (0-length payload) to confirm key possession.

const (
	authChallengeSize = 32
	authKeySize       = 32
	authTagSize       = 16
	authHeaderSize    = 2
	authMaxPayload    = 16 * 1024
	authNonceSize     = 12
	authHelloSize     = 4 + 2 + authChallengeSize // "MWB\x01" + channel + role + challenge
)

var authProtocolMagic = []byte("MWB\x01")

// ErrUnsupportedProtocolVersion is returned when the peer's hello does not
// begin with "MWB\x01".
var ErrUnsupportedProtocolVersion = errors.New("unsupported Mouse Without Borders protocol version")

// AuthenticatedStream implements PowerToys 0.103's AES-256-GCM framed stream.
type AuthenticatedStream struct {
	transport io.ReadWriteCloser
	writer    cipher.AEAD
	reader    cipher.AEAD

	sendMu   sync.Mutex
	sendSeq  uint32
	sendDone bool

	recvMu   sync.Mutex
	recvSeq  uint32
	recvDone bool
	recvBuf  []byte // unread plaintext from the current record
}

// OpenAuthenticatedStream performs the PowerToys 0.103 hello, derives
// directional AES-256-GCM keys, and confirms both directions with record 0.
func OpenAuthenticatedStream(transport io.ReadWriteCloser, isClient, isClipboard bool, pairingKey string) (*AuthenticatedStream, error) {
	if strings.TrimSpace(pairingKey) == "" {
		return nil, fmt.Errorf("pairing key is required")
	}

	transcript := make([]byte, authHelloSize*2)
	var local, remote []byte
	if isClient {
		local = transcript[:authHelloSize]
		remote = transcript[authHelloSize:]
	} else {
		local = transcript[authHelloSize:]
		remote = transcript[:authHelloSize]
	}

	copy(local, authProtocolMagic)
	if isClipboard {
		local[4] = 1
	} else {
		local[4] = 0
	}
	if isClient {
		local[5] = 1
	} else {
		local[5] = 0
	}
	if _, err := rand.Read(local[6:]); err != nil {
		return nil, fmt.Errorf("generate hello challenge: %w", err)
	}

	if _, err := transport.Write(local); err != nil {
		return nil, fmt.Errorf("send protocol hello: %w", err)
	}
	if _, err := io.ReadFull(transport, remote); err != nil {
		return nil, fmt.Errorf("read protocol hello: %w", err)
	}

	if len(remote) < 4 || string(remote[:4]) != string(authProtocolMagic) {
		return nil, ErrUnsupportedProtocolVersion
	}
	wantRole := byte(1)
	if isClient {
		wantRole = 0
	}
	if remote[4] != local[4] || remote[5] != wantRole {
		return nil, fmt.Errorf("connection channel or role mismatch (got channel=%d role=%d, want channel=%d role=%d)",
			remote[4], remote[5], local[4], wantRole)
	}

	keys := pbkdf2SHA512Len(pairingKey, transcript, pbkdf2IterV2, authKeySize*2)
	defer clear(keys)

	var sendKey, recvKey []byte
	if isClient {
		sendKey, recvKey = keys[:authKeySize], keys[authKeySize:]
	} else {
		sendKey, recvKey = keys[authKeySize:], keys[:authKeySize]
	}

	sendAEAD, err := newAESGCM(sendKey)
	if err != nil {
		return nil, err
	}
	recvAEAD, err := newAESGCM(recvKey)
	if err != nil {
		return nil, err
	}

	s := &AuthenticatedStream{
		transport: transport,
		writer:    sendAEAD,
		reader:    recvAEAD,
	}

	// Record zero confirms possession of each directional key.
	if err := s.writeRecord(nil); err != nil {
		return nil, fmt.Errorf("send connection confirmation: %w", err)
	}
	confirm, err := s.readRecord()
	if err != nil {
		return nil, fmt.Errorf("read connection confirmation: %w", err)
	}
	if len(confirm) != 0 {
		return nil, fmt.Errorf("expected empty connection confirmation, got %d bytes", len(confirm))
	}

	return s, nil
}

func newAESGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("aes.NewCipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("cipher.NewGCM: %w", err)
	}
	return aead, nil
}

func nextNonce(seq *uint32) ([authNonceSize]byte, error) {
	var nonce [authNonceSize]byte
	if *seq == math.MaxUint32 {
		return nonce, fmt.Errorf("connection reached record sequence limit")
	}
	binary.BigEndian.PutUint32(nonce[authNonceSize-4:], *seq)
	*seq++
	return nonce, nil
}

func (s *AuthenticatedStream) writeRecord(data []byte) error {
	nonce, err := nextNonce(&s.sendSeq)
	if err != nil {
		return err
	}
	frame := make([]byte, authHeaderSize+len(data)+authTagSize)
	header := frame[:authHeaderSize]
	binary.BigEndian.PutUint16(header, uint16(len(data)))
	s.writer.Seal(frame[authHeaderSize:authHeaderSize], nonce[:], data, header)
	if _, err := s.transport.Write(frame); err != nil {
		return err
	}
	return nil
}

func (s *AuthenticatedStream) readRecord() ([]byte, error) {
	var header [authHeaderSize]byte
	if _, err := io.ReadFull(s.transport, header[:]); err != nil {
		return nil, err
	}
	length := int(binary.BigEndian.Uint16(header[:]))
	if length > authMaxPayload {
		return nil, fmt.Errorf("unexpected record length %d", length)
	}
	body := make([]byte, length+authTagSize)
	if _, err := io.ReadFull(s.transport, body); err != nil {
		return nil, err
	}
	nonce, err := nextNonce(&s.recvSeq)
	if err != nil {
		return nil, err
	}
	plain, err := s.reader.Open(body[:0], nonce[:], body, header[:])
	if err != nil {
		return nil, fmt.Errorf("record authentication failed: %w", err)
	}
	return plain, nil
}

// Write encrypts and writes p in chunks up to 16 KiB.
func (s *AuthenticatedStream) Write(p []byte) (int, error) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.sendDone {
		return 0, io.ErrClosedPipe
	}
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > authMaxPayload {
			n = authMaxPayload
		}
		if err := s.writeRecord(p[:n]); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// Read decrypts and returns plaintext bytes from the stream.
func (s *AuthenticatedStream) Read(p []byte) (int, error) {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	if s.recvDone || len(p) == 0 {
		if s.recvDone {
			return 0, io.EOF
		}
		return 0, nil
	}
	if len(s.recvBuf) == 0 {
		plain, err := s.readRecord()
		if err != nil {
			return 0, err
		}
		if len(plain) == 0 {
			s.recvDone = true
			return 0, io.EOF
		}
		s.recvBuf = plain
	}
	n := copy(p, s.recvBuf)
	s.recvBuf = s.recvBuf[n:]
	return n, nil
}

// CompleteWriting sends a zero-length record to signal end of stream.
func (s *AuthenticatedStream) CompleteWriting() error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.sendDone {
		return nil
	}
	s.sendDone = true
	return s.writeRecord(nil)
}

// Close closes the underlying transport.
func (s *AuthenticatedStream) Close() error {
	return s.transport.Close()
}

// NoPadding marks AuthenticatedStream as an exact-length AEAD stream (no
// 16-byte AES-CBC tail padding required on file transfers).
func (s *AuthenticatedStream) NoPadding() {}
