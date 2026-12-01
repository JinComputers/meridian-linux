package params

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func fallbackAddress(t *testing.T, s *httptest.Server) Address {
	t.Helper()
	host, port, e := net.SplitHostPort(s.Listener.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	n, e := strconv.Atoi(port)
	if e != nil {
		t.Fatal(e)
	}
	return Address{Host: host, Port: n, Pinned: true}
}
func closedAddress(t *testing.T) Address {
	t.Helper()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	host, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	n, _ := strconv.Atoi(port)
	return Address{Host: host, Port: n, Pinned: true}
}
func TestTrialFallbackOnlyBeforeConnection(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		fmt.Fprint(w, `{"contract":"v1","status":"answered","verdict":"ok","key":"synthetic"}`)
	}))
	defer server.Close()
	c := New(Config{Addresses: []Address{closedAddress(t), fallbackAddress(t, server)}, Pins: []string{SPKIPin(server.Certificate())}, WalkBudget: 3 * time.Second})
	a, e := c.StartTrial(context.Background(), "synthetic-device")
	if e != nil || !a.Granted() || count.Load() != 1 {
		t.Fatalf("fallback failure: %v count=%d", e, count.Load())
	}
}
func TestTrialNeverRetryAfterRequestReceived(t *testing.T) {
	var first, second atomic.Int32
	s1 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { first.Add(1); time.Sleep(250 * time.Millisecond) }))
	defer s1.Close()
	s2 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		second.Add(1)
		fmt.Fprint(w, `{"contract":"v1","status":"answered","verdict":"ok","key":"synthetic"}`)
	}))
	defer s2.Close()
	c := New(Config{Addresses: []Address{fallbackAddress(t, s1), fallbackAddress(t, s2)}, Pins: []string{SPKIPin(s1.Certificate()), SPKIPin(s2.Certificate())}, ConnectTimeout: 50 * time.Millisecond, ReadTimeout: 50 * time.Millisecond, WalkBudget: 2 * time.Second})
	_, e := c.StartTrial(context.Background(), "synthetic-device")
	if e == nil || first.Load() != 1 || second.Load() != 0 {
		t.Fatalf("unsafe retry: err=%v first=%d second=%d", e, first.Load(), second.Load())
	}
}

func TestTrialReachesThirdEndpointBeforeSending(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		fmt.Fprint(w, `{"contract":"v1","status":"answered","verdict":"ok","key":"synthetic"}`)
	}))
	defer server.Close()
	c := New(Config{Addresses: []Address{closedAddress(t), closedAddress(t), fallbackAddress(t, server)}, Pins: []string{SPKIPin(server.Certificate())}, WalkBudget: 3 * time.Second})
	a, e := c.StartTrial(context.Background(), "synthetic-device")
	if e != nil || !a.Granted() || count.Load() != 1 {
		t.Fatalf("third fallback failure: %v count=%d", e, count.Load())
	}
}

func TestTrialFallbackAfterStalledTLS(t *testing.T) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			go func() { defer c.Close(); <-done }()
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	n, _ := strconv.Atoi(port)
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		fmt.Fprint(w, `{"contract":"v1","status":"answered","verdict":"ok","key":"synthetic"}`)
	}))
	defer server.Close()
	c := New(Config{Addresses: []Address{{Host: host, Port: n, Pinned: true}, closedAddress(t), fallbackAddress(t, server)}, Pins: []string{SPKIPin(server.Certificate())}, ConnectTimeout: 500 * time.Millisecond, ReadTimeout: time.Second, WalkBudget: 600 * time.Millisecond})
	a, e := c.StartTrial(context.Background(), "synthetic-device")
	if e != nil || !a.Granted() || count.Load() != 1 {
		t.Fatalf("TLS fallback failure: %v count=%d", e, count.Load())
	}
}
