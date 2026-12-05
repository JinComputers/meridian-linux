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
