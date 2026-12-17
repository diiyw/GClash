package main

import (
	"net"
	"os"
	"testing"
)

// Exercise the Windows packet relay on a real isolated Linux TUN interface.
func TestBridgeServer(t *testing.T) {
	if os.Getenv("GCLASH_TUN_NETNS") != "1" || os.Getenv("GCLASH_TEST_BRIDGE") != "1" {
		t.Skip("requires isolated namespace")
	}
	conn, err := net.FileConn(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	handle(t.Context(), conn)
}
