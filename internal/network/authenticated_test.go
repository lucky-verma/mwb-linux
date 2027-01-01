package network

import (
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/lucky-verma/mwb-linux/internal/protocol"
)

func TestAuthenticatedControl(t *testing.T) {
	SetAuthenticatedStream(true)
	defer SetAuthenticatedStream(false)
	port := freePort(t)
	stop := make(chan struct{})
	defer close(stop)
	incoming, err := ListenAndAccept(port, testKey, "server", "127.0.0.1", nil, stop)
	if err != nil {
		t.Fatal(err)
	}
	client, err := Connect(fmt.Sprintf("127.0.0.1:%d", port), testKey, "client", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	select {
	case server := <-incoming:
		defer func() { _ = server.Close() }()
		for _, c := range []*Conn{client, server} {
			if err := c.raw.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			pkt, err := c.RecvPacket()
			if err != nil || pkt.Type != protocol.HeartbeatEx || pkt.Src != c.RemoteID || pkt.MachineName() != c.RemoteName {
				t.Fatalf("expected heartbeat after identification: %+v, %v", pkt, err)
			}
		}
		if client.RemoteName != "server" || server.RemoteName != "client" || client.RemoteID != server.MachineID || server.RemoteID != client.MachineID {
			t.Fatal("incorrect peer identity")
		}
		if err := client.ReturnToPeer(128, 32000); err != nil {
			t.Fatal(err)
		}
		back, err := server.RecvPacket()
		if err != nil || back.Type != protocol.NextMachine || back.Src != client.MachineID || back.Des != server.MachineID ||
			back.Mouse != (protocol.MouseData{X: 128, Y: 32000, WheelDelta: int32(server.MachineID)}) {
			t.Fatalf("unexpected return request: %+v, %v", back, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no control connection")
	}
}

func TestAuthenticatedStreamBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		clipboard bool
	}{
		{"wrong key", "different", false}, {"wrong channel", testKey, true}, {"missing end", testKey, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()
			client, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			server, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = server.Close() }()
			for _, raw := range []net.Conn{client, server} {
				if err := raw.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() { _, err := openAuthenticated(server, testKey, false, false); done <- err }()
			c, err := openAuthenticated(client, tc.key, true, tc.clipboard)
			peerErr := <-done
			if tc.name != "missing end" {
				if err == nil || peerErr == nil {
					t.Fatalf("expected rejection on both sides: %v, %v", err, peerErr)
				}
				return
			}
			if err != nil || peerErr != nil {
				t.Fatalf("setup: %v, %v", err, peerErr)
			}
			_ = server.Close()
			if err := c.ExpectEnd(); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("unverified EOF: %v", err)
			}
		})
	}
}
