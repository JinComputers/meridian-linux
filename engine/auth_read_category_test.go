package engine

import (
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
)

func TestAuthReadCategoriesAreSafe(t *testing.T) {
	for _, tc := range []struct {
		stage string
		err   error
		want  string
	}{
		{"noise", fmt.Errorf("sensitive-host: %w", io.EOF), "silent-noise-eof"},
		{"auth", fmt.Errorf("sensitive-host: %w", syscall.ECONNRESET), "silent-auth-reset"},
		{"auth", &net.DNSError{IsTimeout: true, Name: "sensitive-host"}, "silent-auth-timeout"},
		{"noise", errors.New("secret-key"), "silent-noise-other"},
	} {
		e := classifyAuthRead(tc.stage, tc.err)
		if !errors.Is(e, errAuthSilent) || silentCategory(e) != tc.want || e.Error() != "gateway response unavailable" {
			t.Fatalf("unsafe or unexpected %s: %v", tc.want, e)
		}
	}
}

func TestSilentRungDoesNotExposeCandidate(t *testing.T) {
	e := annotateRung(classifyAuthRead("noise", fmt.Errorf("private %w", io.EOF)), candidate{name: "A", host: "private.example", sni: "secret", port: 443, transport: transTCP})
	if got := silentCategory(e); got != "silent-noise-eof-rA-tcp-p443" {
		t.Fatal(got)
	}
	e = annotateRung(classifyAuthRead("auth", io.EOF), candidate{name: "secret.example", port: 99999})
	if got := silentCategory(e); got != "silent-auth-eof-runknown-udp-p0" {
		t.Fatal(got)
	}
}
