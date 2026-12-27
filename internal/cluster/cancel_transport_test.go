//go:build linux

package cluster

import (
	"context"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func TestAuthenticatedCancellationTransport(t *testing.T) {
	g := sampleGeneration()
	gate, _ := newReadinessGate(context.Background(), 2*time.Second)
	defer gate.cancel()
	c, e := startCancelEndpoint(g, gate, peerUID)
	if e != nil {
		t.Fatal(e)
	}
	defer c.close()
	if other, e := startCancelEndpoint(g, gate, peerUID); e == nil {
		other.close()
		t.Fatal("endpoint collision accepted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	code, e := requestCancellation(ctx, g, peerUID)
	if e != nil || code != ackCanceled || gate.result() != canceled {
		t.Fatal(code, e)
	}
	code, e = requestCancellation(ctx, g, peerUID)
	if e != nil || code != alreadyCanceled {
		t.Fatal("duplicate ack", code, e)
	}
	c.close()
	if _, e = requestCancellation(ctx, g, peerUID); e == nil {
		t.Fatal("endpoint retained")
	}
}
func TestReadyCommitTransport(t *testing.T) {
	g := sampleGeneration()
	gate, _ := newReadinessGate(context.Background(), 2*time.Second)
	defer gate.cancel()
	c, e := startCancelEndpoint(g, gate, peerUID)
	if e != nil {
		t.Fatal(e)
	}
	defer c.close()
	if !gate.commitReady() {
		t.Fatal("ready")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	code, e := requestCancellation(ctx, g, peerUID)
	if e != nil || code != alreadyReady || gate.result() != readyCommitted {
		t.Fatal(code, e)
	}
}
func TestWrongServerUIDNoTokenSent(t *testing.T) {
	g := sampleGeneration()
	address, _ := g.address()
	ln, e := listenCancelAddress(address)
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	received := make(chan int, 1)
	go func() {
		c, e := ln.AcceptUnix()
		if e != nil {
			received <- -1
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(time.Second))
		b, e := io.ReadAll(c)
		if e != nil {
			received <- -1
			return
		}
		received <- len(b)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, e = requestCancellation(ctx, g, func(*net.UnixConn) (uint32, error) { return uint32(os.Geteuid()) + 1, nil }); e == nil {
		t.Fatal("wrong peer accepted")
	}
	select {
	case n := <-received:
		if n != 0 {
			t.Fatal("credentials transmitted to wrong UID", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not close")
	}
}
func TestWrongClientAndMalformedFrames(t *testing.T) {
	g := sampleGeneration()
	gate, _ := newReadinessGate(context.Background(), 4*time.Second)
	defer gate.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	bad, e := startCancelEndpoint(g, gate, func(*net.UnixConn) (uint32, error) { return uint32(os.Geteuid()) + 1, nil })
	if e != nil {
		t.Fatal(e)
	}
	if _, e = requestCancellation(ctx, g, peerUID); e == nil {
		t.Fatal("wrong client authenticated")
	}
	bad.close()
	if gate.result() != waiting {
		t.Fatal("wrong client canceled")
	}
	c, e := startCancelEndpoint(g, gate, peerUID)
	if e != nil {
		t.Fatal(e)
	}
	defer c.close()
	address, _ := g.address()
	frame, _ := g.frame()
	for _, b := range [][]byte{frame[:37], append(frame[:], 9), append([]byte("BAD!"), frame[4:]...)} {
		conn, e := net.DialUnix("unix", nil, &net.UnixAddr{Name: address, Net: "unix"})
		if e != nil {
			t.Fatal(e)
		}
		conn.SetDeadline(time.Now().Add(time.Second))
		_ = writeFull(conn, b)
		_ = conn.CloseWrite()
		r, _ := io.ReadAll(conn)
		conn.Close()
		if len(r) != 0 || gate.result() != waiting {
			t.Fatal("malformed authenticated frame accepted")
		}
	}
}
