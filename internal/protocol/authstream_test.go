// internal/protocol/authstream_test.go
package protocol

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
)

func tcpPipe(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	sCh := make(chan net.Conn, 1)
	go func() {
		conn, _ := ln.Accept()
		sCh <- conn
	}()
	cRaw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	sRaw := <-sCh
	if sRaw == nil {
		_ = cRaw.Close()
		t.Fatal("accept failed")
	}
	t.Cleanup(func() {
		_ = cRaw.Close()
		_ = sRaw.Close()
	})
	return cRaw, sRaw
}

func openAuthPair(t *testing.T, clientKey, serverKey string, isClipboard bool) (*AuthenticatedStream, *AuthenticatedStream, error, error) {
	t.Helper()
	cRaw, sRaw := tcpPipe(t)

	type res struct {
		s   *AuthenticatedStream
		err error
	}
	cCh := make(chan res, 1)
	sCh := make(chan res, 1)

	go func() {
		s, err := OpenAuthenticatedStream(cRaw, true, isClipboard, clientKey)
		cCh <- res{s, err}
	}()
	go func() {
		s, err := OpenAuthenticatedStream(sRaw, false, isClipboard, serverKey)
		sCh <- res{s, err}
	}()

	cr := <-cCh
	sr := <-sCh
	return cr.s, sr.s, cr.err, sr.err
}

func TestAuthenticatedStream_RoundTrip(t *testing.T) {
	for _, isClipboard := range []bool{false, true} {
		c, s, cerr, serr := openAuthPair(t, "TestSecurityKey123!", "TestSecurityKey123!", isClipboard)
		if cerr != nil || serr != nil {
			t.Fatalf("open failed (clipboard=%v): client=%v server=%v", isClipboard, cerr, serr)
		}

		// Payload larger than 16 KiB exercises multi-record framing.
		want := bytes.Repeat([]byte("mwb-0.103-payload-"), 1200)
		errCh := make(chan error, 1)
		go func() {
			_, err := c.Write(want)
			errCh <- err
		}()

		got := make([]byte, len(want))
		if _, err := io.ReadFull(s, got); err != nil {
			t.Fatalf("ReadFull: %v", err)
		}
		if err := <-errCh; err != nil {
			t.Fatalf("Write: %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Fatal("decrypted payload did not match")
		}

		// Reverse direction + CompleteWriting -> EOF.
		go func() {
			_ = s.CompleteWriting()
		}()
		buf := make([]byte, 16)
		if n, err := c.Read(buf); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("after CompleteWriting: n=%d err=%v, want 0, EOF", n, err)
		}
	}
}

func TestAuthenticatedStream_WrongKeyFails(t *testing.T) {
	_, _, cerr, serr := openAuthPair(t, "KeyOne1234567890!", "KeyTwo1234567890!", false)
	if cerr == nil && serr == nil {
		t.Fatal("expected authentication failure with mismatched keys")
	}
}

func TestAuthenticatedStream_WrongProtocolMagic(t *testing.T) {
	cRaw, sRaw := tcpPipe(t)

	go func() {
		_, _ = sRaw.Write(bytes.Repeat([]byte("X"), authHelloSize))
	}()
	_, err := OpenAuthenticatedStream(cRaw, true, false, "TestSecurityKey123!")
	if !errors.Is(err, ErrUnsupportedProtocolVersion) {
		t.Fatalf("err = %v, want ErrUnsupportedProtocolVersion", err)
	}
}
