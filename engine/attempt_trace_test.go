package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestAttemptCollectorSafeConcurrentBounded(t *testing.T) {
	var a attemptCollector
	c := candidate{name: "A", host: "secret.example", port: 443, transport: transTCP}
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a.add(c, fmt.Errorf("sensitive %w", syscall.ECONNREFUSED))
			a.add(c, classifyAuthRead("noise", io.EOF))
			a.add(c, context.Canceled)
		}(i)
	}
	wg.Wait()
	got := a.snapshot()
	if strings.Contains(got, "secret") || strings.Contains(got, "sensitive") || strings.Contains(got, "cancel") {
		t.Fatal(got)
	}
	if !strings.Contains(got, "transport-refused-rA-tcp-p443") || !strings.Contains(got, "silent-noise-eof-rA-tcp-p443") || len(strings.Split(got, "\n")) != 2 {
		t.Fatal(got)
	}
	e := &attemptReportError{err: errors.New("private"), report: got}
	if AttemptDiagnostics(fmt.Errorf("wrap: %w", e)) != got {
		t.Fatal("missing report")
	}
}
func TestAttemptCollectorLimit(t *testing.T) {
	var a attemptCollector
	for i := 0; i < 100; i++ {
		a.add(candidate{name: "A", port: int32(1 + i), transport: transTCP}, syscall.ECONNREFUSED)
	}
	if got := len(strings.Split(a.snapshot(), "\n")); got != 32 {
		t.Fatal(got)
	}
}
