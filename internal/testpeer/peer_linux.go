//go:build linux

// Package testpeer connects two MWB clients over loopback for tests.
package testpeer

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/lucky-verma/mwb-linux/internal/network"
)

// ControlPair returns both ends of an established control connection.
func ControlPair(t *testing.T) (*network.Conn, *network.Conn) {
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	stop := make(chan struct{})
	incoming, err := network.ListenAndAccept(port, "TestSecurityKey!!", "windows", "127.0.0.1", nil, stop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(stop) })

	client, err := network.Connect(fmt.Sprintf("127.0.0.1:%d", port), "TestSecurityKey!!", "linux", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	var server *network.Conn
	select {
	case server = <-incoming:
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not return the control connection")
	}
	t.Cleanup(func() { _ = server.Close() })

	return client, server
}
