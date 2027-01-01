// internal/protocol/crypto.go
package protocol

import (
	"crypto/pbkdf2"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	aesKeySize   = 32
	aesBlockSize = 16
	pbkdf2Iter   = 50000
	initialIVStr = "18446744073709551615"
)

// pbkdf2Salt returns the UTF-16LE encoding of "18446744073709551615" (40 bytes).
func pbkdf2Salt() []byte {
	s := initialIVStr
	salt := make([]byte, len(s)*2)
	for i, c := range s {
		binary.LittleEndian.PutUint16(salt[i*2:], uint16(c))
	}
	return salt
}

// DeriveKey derives a 32-byte AES-256 key using PBKDF2-SHA512 with 50,000 iterations.
func DeriveKey(securityKey string) []byte {
	return pbkdf2SHA512(securityKey, pbkdf2Salt(), pbkdf2Iter)
}

// pbkdf2SHA512 derives an AES-256 key with the standard library's PBKDF2.
// pbkdf2.Key fails only for a non-positive key length or, in FIPS 140-only
// mode, for keys under 112 bits, salts under 128 bits or non-SHA-2/3 hashes.
// Every caller passes a 32-byte key length, SHA-512 and a salt of at least
// SaltSize bytes, so an error here is a programming error.
func pbkdf2SHA512(password string, salt []byte, iter int) []byte {
	return pbkdf2SHA512Len(password, salt, iter, aesKeySize)
}

func pbkdf2SHA512Len(password string, salt []byte, iter, keyLen int) []byte {
	key, err := pbkdf2.Key(sha512.New, password, salt, iter, keyLen)
	if err != nil {
		panic("protocol: PBKDF2 rejected fixed parameters: " + err.Error())
	}
	return key
}

// FixedIV returns the 16-byte IV for AES-CBC (ASCII "1844674407370955").
func FixedIV() []byte {
	s := initialIVStr
	if len(s) > aesBlockSize {
		s = s[:aesBlockSize]
	}
	return []byte(s)
}

// Get24BitHash computes the MWB magic number from the security key.
func Get24BitHash(key string) uint32 {
	if key == "" {
		return 0
	}
	buf := make([]byte, PacketSize)
	for i := 0; i < len(key) && i < PacketSize; i++ {
		buf[i] = byte(key[i])
	}
	h := sha512.New()
	h.Write(buf)
	hash := h.Sum(nil)
	for i := 0; i < 50000; i++ {
		h.Reset()
		h.Write(hash)
		hash = h.Sum(nil)
	}
	return uint32((int(hash[0]) << 23) + (int(hash[1]) << 16) + (int(hash[len(hash)-1]) << 8) + int(hash[2]))
}

// StampPacket sets the magic number and checksum in a marshaled packet buffer.
func StampPacket(buf []byte, magic uint32) {
	buf[3] = byte((magic >> 24) & 0xFF)
	buf[2] = byte((magic >> 16) & 0xFF)
	buf[1] = 0
	for i := 2; i < PacketSize; i++ {
		buf[1] = buf[1] + buf[i]
	}
}

// ErrMagicMismatch marks a packet whose security-key magic is not ours. Either
// the two sides hold different security keys, or the stream is encrypted under
// the other PowerToys scheme and decrypts to noise; the bytes cannot tell
// these apart.
var ErrMagicMismatch = errors.New("magic mismatch")

// ValidatePacket checks the magic number and checksum.
func ValidatePacket(buf []byte, magic uint32) error {
	wireMagic := uint32(buf[3])<<24 + uint32(buf[2])<<16
	expectedMagic := magic & 0xFFFF0000
	if wireMagic != expectedMagic {
		return fmt.Errorf("%w: wire=0x%08X expected=0x%08X", ErrMagicMismatch, wireMagic, expectedMagic)
	}
	var checksum byte
	for i := 2; i < PacketSize; i++ {
		checksum += buf[i]
	}
	if buf[1] != checksum {
		return fmt.Errorf("checksum mismatch: wire=0x%02X computed=0x%02X", buf[1], checksum)
	}
	return nil
}

// ClearStamp zeroes bytes 1-3 after validation.
func ClearStamp(buf []byte) {
	buf[1] = 0
	buf[2] = 0
	buf[3] = 0
}

// --- PowerToys per-connection key material (PowerToys >= 0.101) ---
//
// PowerToys PRs #48742 and #49600 changed the MWB wire crypto:
//   * every encrypted stream is now prefixed with a 32-byte CLEARTEXT header
//     holding a random 16-byte PBKDF2 salt followed by a random 16-byte AES IV,
//     replacing the old fixed salt/IV derived from initialIVStr;
//   * the PBKDF2 iteration count went from 50,000 to 100,000.
// The magic number (Get24BitHash) was NOT changed.

const (
	// SaltSize is the length of the per-connection PBKDF2 salt.
	SaltSize = 16
	// HeaderSize is the cleartext salt+IV header sent at the head of each stream.
	HeaderSize = SaltSize + aesBlockSize
	// pbkdf2IterV2 matches PowerToys' KeyDerivationIterations.
	pbkdf2IterV2 = 100000
)

// DeriveKeyWithSalt derives a 32-byte AES-256 key from the security key and a
// per-connection salt, mirroring PowerToys' Encryption.GenLegalKey(salt).
func DeriveKeyWithSalt(securityKey string, salt []byte) []byte {
	return pbkdf2SHA512(securityKey, salt, pbkdf2IterV2)
}
