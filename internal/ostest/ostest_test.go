package ostest

import (
	"net"
	"testing"
)

func TestListenerClosed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if ListenerClosed(t, ln) {
		t.Fatal("an open listener reads closed")
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if !ListenerClosed(t, ln) {
		t.Fatal("a closed listener reads open")
	}
}
