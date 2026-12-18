package netgear

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func checkCLIModes(*testing.T, context.Context, *nativeCLI) {}

func TestCancelTelnetLoginClosesSocket(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().(*net.TCPAddr)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		session, err := openNativeCLI(ctx, "127.0.0.1", uint16(address.Port), "admin", "fixture-password")
		if session != nil {
			session.close()
		}
		result <- err
	}()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte{255, 251, 1}); err != nil {
		t.Fatal(err)
	}
	var reply [3]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil || reply != [3]byte{255, 253, 1} {
		t.Fatalf("negotiation = %v, %v", reply, err)
	}
	cancel()
	if err := <-result; err == nil {
		t.Fatal("canceled login succeeded")
	}
	if err := conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(reply[:]); err != io.EOF {
		t.Fatalf("canceled login left its socket open: %v", err)
	}
}
