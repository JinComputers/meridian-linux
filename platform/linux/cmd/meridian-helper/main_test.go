//go:build linux

package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JinComputers/meridian-desktop/core"
)

func dialTest(t *testing.T, h *helper) net.Conn {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, e := l.Accept()
		_ = l.Close()
		if e == nil {
			h.serve(c, uint32(os.Getuid()))
		}
	}()
	c, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err = core.PerformControlHelloAsClient(c, "test"); err != nil {
		t.Fatal(err)
	}
	msg, err := core.ReadControlMessage(c)
	if err != nil || msg.Type != core.ControlState {
		t.Fatalf("initial state: %v %v", msg, err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
func sendConnect(t *testing.T, c net.Conn) {
	t.Helper()
	if err := core.WriteControlMessage(c, core.ControlConnect, core.ControlConnectPayload{KeyMaterial: "test-only-synthetic"}); err != nil {
		t.Fatal(err)
	}
}
func TestNetworkDisabledByDefault(t *testing.T) {
	h := &helper{clients: map[*client]bool{}}
	c := dialTest(t, h)
	sendConnect(t, c)
	msg, err := core.ReadControlMessage(c)
	if err != nil || msg.Type != core.ControlError {
		t.Fatalf("wanted refusal: %v %v", msg, err)
	}
	e, err := core.DecodeControlPayload[core.ControlErrorPayload](msg)
	if err != nil || e.Code != "not_ready" {
		t.Fatalf("unexpected error: %v %v", e, err)
	}
	h.shutdown()
}
func TestSingleSessionAndShutdownWaitsForCleanup(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})
	cleanup := make(chan struct{})
	h := &helper{clients: map[*client]bool{}, enabled: true, run: func(ctx context.Context, _ core.ControlConnectPayload) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-cleanup
	}}
	a := dialTest(t, h)
	b := dialTest(t, h)
	sendConnect(t, a)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("session did not start")
	}
	sendConnect(t, b)
	msg, err := core.ReadControlMessage(b)
	if err != nil || msg.Type != core.ControlError {
		t.Fatalf("parallel connection accepted: %v %v", msg, err)
	}
	e, err := core.DecodeControlPayload[core.ControlErrorPayload](msg)
	if err != nil || e.Code != core.ControlErrAlreadyRunning {
		t.Fatalf("unexpected response: %v %v", e, err)
	}
	done := make(chan struct{})
	go func() { h.shutdown(); close(done) }()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("session not cancelled")
	}
	select {
	case <-done:
		t.Fatal("shutdown returned before cleanup")
	case <-time.After(50 * time.Millisecond):
	}
	close(cleanup)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not finish")
	}
	h.mu.Lock()
	closed := h.closing
	active := h.cancel != nil
	h.mu.Unlock()
	if !closed || active {
		t.Fatal("incorrect final state")
	}
}

func TestReconnectWaitsForPriorCleanup(t *testing.T) {
	started := make(chan int, 2)
	cleaning := make(chan struct{})
	release := make(chan struct{})
	runs := 0
	h := &helper{clients: map[*client]bool{}, enabled: true, run: func(ctx context.Context, _ core.ControlConnectPayload) {
		runs++
		n := runs
		started <- n
		<-ctx.Done()
		if n == 1 {
			close(cleaning)
			<-release
		}
	}}
	a := dialTest(t, h)
	b := dialTest(t, h)
	sendConnect(t, a)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no first session")
	}
	if err := core.WriteControlMessage(a, core.ControlDisconnect, struct{}{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cleaning:
	case <-time.After(time.Second):
		t.Fatal("cleanup did not start")
	}
	sendConnect(t, b)
	msg, err := core.ReadControlMessage(b)
	if err != nil || msg.Type != core.ControlError {
		t.Fatalf("second connection accepted during cleanup: %v", err)
	}
	e, err := core.DecodeControlPayload[core.ControlErrorPayload](msg)
	if err != nil || e.Code != core.ControlErrAlreadyRunning {
		t.Fatalf("unexpected error %v %v", e, err)
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		h.mu.Lock()
		active := h.cancel != nil
		h.mu.Unlock()
		if !active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first session did not finish")
		}
		time.Sleep(time.Millisecond)
	}
	sendConnect(t, b)
	select {
	case n := <-started:
		if n != 2 {
			t.Fatal("unexpected run")
		}
	case <-time.After(time.Second):
		t.Fatal("retry not started after cleanup")
	}
	h.shutdown()
}

func TestBroadcastFailureNeverExposesRawError(t *testing.T) {
	for _, tc := range []struct{ input, expected string }{
		{"resolve", "resolve"},
		{"silent-noise-eof", "silent-noise-eof"},
		{"silent-noise-reset", "silent-noise-reset"},
		{"silent-noise-timeout", "silent-noise-timeout"},
		{"silent-noise-other", "silent-noise-other"},
		{"silent-auth-eof", "silent-auth-eof"},
		{"silent-auth-reset", "silent-auth-reset"},
		{"silent-auth-timeout", "silent-auth-timeout"},
		{"silent-auth-other", "silent-auth-other"},
		{"silent-auth-secret-host", ""},
		{core.FailureSystemDNSUnavailable, core.FailureSystemDNSUnavailable},
		{"synthetic-private-value", ""},
	} {
		a, b := net.Pipe()
		h := &helper{clients: map[*client]bool{&client{conn: a}: true}}
		done := make(chan struct{})
		go func() {
			_ = h.broadcast(core.ControlError, core.ControlErrorPayload{Code: core.ControlErrConnectFailed, Message: "synthetic-private-value", Failure: tc.input})
			close(done)
		}()
		env, err := core.ReadControlMessage(b)
		if err != nil {
			t.Fatal(err)
		}
		got, err := core.DecodeControlPayload[core.ControlErrorPayload](env)
		if err != nil || got.Failure != tc.expected || got.Message != "Не удалось подключиться" {
			t.Fatalf("unexpected sanitized failure: %+v %v", got, err)
		}
		<-done
		a.Close()
		b.Close()
	}
}

func TestCleanupFailureSurvivesClientReconnect(t *testing.T) {
	store := &core.Store{Path: filepath.Join(t.TempDir(), "journal.json")}
	if err := store.Save(&core.State{PID: os.Getpid(), StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	h := &helper{clients: map[*client]bool{}, store: store}
	if err := h.broadcast(core.ControlState, core.ControlStatePayload{Connected: true}); err != nil {
		t.Fatal(err)
	}
	first := dialTest(t, h)
	done := make(chan struct{})
	go func() {
		_ = h.broadcast(core.ControlError, core.ControlErrorPayload{Message: "synthetic-secret", Failure: "synthetic-secret"})
		close(done)
	}()
	if msg, err := core.ReadControlMessage(first); err != nil || msg.Type != core.ControlError {
		t.Fatalf("initial error missing: %v %v", msg, err)
	}
	<-done
	_ = first.Close()
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, e := l.Accept()
		_ = l.Close()
		if e == nil {
			h.serve(c, uint32(os.Getuid()))
		}
	}()
	second, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := core.PerformControlHelloAsClient(second, "test"); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		msg, err := core.ReadControlMessage(second)
		if err != nil || msg.Type != core.ControlError {
			t.Fatalf("expected retained error, got %v %v", msg, err)
		}
		got, err := core.DecodeControlPayload[core.ControlErrorPayload](msg)
		if err != nil || got.Code != "cleanup_failed" || got.Failure != "" || got.Message != "Не удалось подключиться" {
			t.Fatalf("unexpected error: %+v %v", got, err)
		}
	}
	check()
	if err := core.WriteControlMessage(second, core.ControlStatusQuery, nil); err != nil {
		t.Fatal(err)
	}
	check()
	h.shutdown()
}

func TestLogsQueryDoesNotDiscloseRawErrorsOrChangeState(t *testing.T) {
	h := &helper{clients: map[*client]bool{}}
	c := dialTest(t, h)
	h.mu.Lock()
	h.lastError = &core.ControlErrorPayload{Code: "synthetic-secret", Message: "synthetic-secret", Failure: "synthetic-secret"}
	h.mu.Unlock()
	if err := core.WriteControlMessage(c, core.ControlLogsQuery, nil); err != nil {
		t.Fatal(err)
	}
	msg, err := core.ReadControlMessage(c)
	if err != nil || msg.Type != core.ControlLogs {
		t.Fatalf("unexpected response: %v %v", msg.Type, err)
	}
	out, err := core.DecodeControlPayload[core.ControlLogsPayload](msg)
	if err != nil || len(out.Lines) == 0 {
		t.Fatalf("unexpected lines: %q, %v", out.Lines, err)
	}
	joined := strings.Join(out.Lines, "\n")
	if strings.Contains(joined, "synthetic-secret") || strings.Contains(joined, "Подробный журнал службы недоступен.") {
		t.Fatalf("unexpected or unsafe lines: %q", out.Lines)
	}
	h.mu.Lock()
	h.lastError.Failure = "blocked-nolinks"
	h.mu.Unlock()
	if err := core.WriteControlMessage(c, core.ControlLogsQuery, nil); err != nil {
		t.Fatal(err)
	}
	msg, err = core.ReadControlMessage(c)
	if err != nil || msg.Type != core.ControlLogs {
		t.Fatalf("unexpected response: %v %v", msg.Type, err)
	}
	out, err = core.DecodeControlPayload[core.ControlLogsPayload](msg)
	if err != nil || len(out.Lines) < 2 || out.Lines[len(out.Lines)-1] != "Последняя категория ошибки: blocked-nolinks" {
		t.Fatalf("unexpected lines: %q, %v", out.Lines, err)
	}
	h.mu.Lock()
	h.lastError.Failure = "blocked-nolinks"
	h.lastError.Diagnostic = "silent-noise-eof-rA-tcp-p443"
	h.mu.Unlock()
	if err := core.WriteControlMessage(c, core.ControlLogsQuery, nil); err != nil {
		t.Fatal(err)
	}
	msg, err = core.ReadControlMessage(c)
	if err != nil || msg.Type != core.ControlLogs {
		t.Fatalf("unexpected response: %v %v", msg.Type, err)
	}
	out, err = core.DecodeControlPayload[core.ControlLogsPayload](msg)
	if err != nil || len(out.Lines) < 3 || out.Lines[len(out.Lines)-2] != "Выбранная ошибка обмена (локальная ступень): silent-noise-eof-rA-tcp-p443" || out.Lines[len(out.Lines)-1] != "Последняя категория ошибки: blocked-nolinks" {
		t.Fatalf("unexpected lines: %q, %v", out.Lines, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lastError == nil || h.lastError.Code != "synthetic-secret" {
		t.Fatal("query modified error state")
	}
}

func TestLogsQueryIncludesSanitizedEngineAndStateEvents(t *testing.T) {
	h := &helper{clients: map[*client]bool{}}
	_ = h.broadcast(core.ControlEvent, core.EngineEvent{Kind: "log", Reason: "A: транспорт не поднялся: context deadline exceeded"})
	_ = h.broadcast(core.ControlEvent, core.EngineEvent{Kind: "log", Reason: "secret.example password=leak"})
	_ = h.broadcast(core.ControlState, core.ControlStatePayload{Connected: true, Winner: "R", TunnelInfo: &core.TunnelInfo{MTU: 1200}})
	_ = h.broadcast(core.ControlReconnecting, core.ControlReconnectingPayload{Attempt: 2})
	_ = h.broadcast(core.ControlError, core.ControlErrorPayload{Code: core.ControlErrConnectFailed, Failure: "apply", Diagnostic: "apply-nft", Message: "raw secret path /etc/foo"})
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		conn, e := l.Accept()
		_ = l.Close()
		if e == nil {
			h.serve(conn, uint32(os.Getuid()))
		}
	}()
	c, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := core.PerformControlHelloAsClient(c, "test"); err != nil {
		t.Fatal(err)
	}
	if snap, err := core.ReadControlMessage(c); err != nil || snap.Type != core.ControlError {
		t.Fatalf("expected snapshot error: %v %v", snap, err)
	}
	if err := core.WriteControlMessage(c, core.ControlLogsQuery, nil); err != nil {
		t.Fatal(err)
	}
	msg, err := core.ReadControlMessage(c)
	if err != nil || msg.Type != core.ControlLogs {
		t.Fatalf("unexpected response: %v %v", msg.Type, err)
	}
	out, err := core.DecodeControlPayload[core.ControlLogsPayload](msg)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(out.Lines, "\n")
	for _, want := range []string{
		"лестница: A: транспорт не поднялся — нет ответа за отведённое время",
		"состояние: подключено (winner=R, mtu=1200, reconnects=0)",
		"состояние: переподключение (попытка 2)",
		"Диагностика этапа: apply-nft",
		"Последняя категория ошибки: apply",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	for _, forbidden := range []string{"secret.example", "password=leak", "/etc/foo", "raw secret"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("leaked %q in %q", forbidden, joined)
		}
	}
}

func TestSafeRungFailure(t *testing.T) {
	for _, tc := range []struct {
		s  string
		ok bool
	}{
		{"silent-noise-eof-rA-tcp-p443", true}, {"silent-auth-timeout-runknown-relay-p0", true},
		{"silent-noise-eof-rA-tcp-p65536", false}, {"silent-noise-eof-rA-tcp-p0443", false},
		{"silent-noise-eof-rprivate-host-tcp-p443", false}, {"silent-noise-eof-rA-tcp-p443 secret", false},
	} {
		if got := safeRungFailure(tc.s); got != tc.ok {
			t.Errorf("%q: %v", tc.s, got)
		}
	}
}

func TestBroadcastKeepsOnlySafeDiagnostic(t *testing.T) {
	h := &helper{}
	if err := h.broadcast(core.ControlError, core.ControlErrorPayload{Failure: "blocked-nolinks", Diagnostic: "silent-noise-eof-rA-tcp-p443"}); err != nil {
		t.Fatal(err)
	}
	if h.lastError == nil || h.lastError.Failure != "blocked-nolinks" || h.lastError.Diagnostic != "silent-noise-eof-rA-tcp-p443" {
		t.Fatalf("unexpected result: %#v", h.lastError)
	}
	if err := h.broadcast(core.ControlError, core.ControlErrorPayload{Failure: "blocked-nolinks", Diagnostic: "silent-noise-eof-rA-tcp-p443 secret"}); err != nil {
		t.Fatal(err)
	}
	if h.lastError.Diagnostic != "" {
		t.Fatal("unsafe diagnostic retained")
	}
}

func TestSafeAttempt(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want bool
	}{
		{"transport-timeout-rA-tls-p443", true},
		{"transport-refused-rZ-tcp-p65535", true},
		{"silent-noise-eof-rA-tcp-p443", true},
		{"transport-timeout-rserver.example-tcp-p443", false},
		{"transport-refused-rA-tcp-p65536", false},
		{"transport-timeout-rA-tls-p0443", false},
		{"transport-other-rA-tcp-p443 secret", false},
	} {
		if got := safeAttempt(tc.s); got != tc.want {
			t.Errorf("%q: %v", tc.s, got)
		}
	}
}

func TestBroadcastFiltersAttemptDiagnostics(t *testing.T) {
	h := &helper{clients: map[*client]bool{}}
	raw := "transport-refused-rA-tcp-p443\nprivate.example\nsilent-noise-eof-rB-udp-p8443\ntransport-other-rA-tcp-p443 secret"
	if err := h.broadcast(core.ControlError, core.ControlErrorPayload{Failure: "blocked-nolinks", Attempts: raw}); err != nil {
		t.Fatal(err)
	}
	if h.lastError == nil || h.lastError.Attempts != "transport-refused-rA-tcp-p443\nsilent-noise-eof-rB-udp-p8443" {
		t.Fatalf("unsafe or missing attempts: %+v", h.lastError)
	}
}


func TestControlConnectAcceptsTunnelOnlyAndRUDirect(t *testing.T) {
	for _, payload := range []core.ControlConnectPayload{
		{KeyMaterial: "test-only-synthetic", TunnelOnly: true, TunnelDomains: []string{"youtube.com", "91.108.4.0/22"}},
		{KeyMaterial: "test-only-synthetic", RUDirect: true, DirectDomains: []string{"example.ru"}},
	} {
		called := make(chan core.ControlConnectPayload, 1)
		h := &helper{clients: map[*client]bool{}, enabled: true, run: func(_ context.Context, p core.ControlConnectPayload) {
			called <- p
		}}
		c := dialTest(t, h)
		if err := core.WriteControlMessage(c, core.ControlConnect, payload); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-called:
			if got.TunnelOnly != payload.TunnelOnly || got.RUDirect != payload.RUDirect {
				t.Fatalf("mismatch: got %+v, want %+v", got, payload)
			}
		case <-time.After(time.Second):
			t.Fatal("split-tunnel connect was not accepted")
		}
		h.shutdown()
	}

	// TunnelApps remains rejected until AppSplitRouter is implemented.
	h := &helper{clients: map[*client]bool{}, enabled: true, run: func(context.Context, core.ControlConnectPayload) {
		t.Fatal("unexpected run for unsupported TunnelApps")
	}}
	c := dialTest(t, h)
	if err := core.WriteControlMessage(c, core.ControlConnect, core.ControlConnectPayload{KeyMaterial: "test-only-synthetic", TunnelOnly: true, TunnelApps: []string{"/usr/bin/curl"}}); err != nil {
		t.Fatal(err)
	}
	msg, err := core.ReadControlMessage(c)
	if err != nil || msg.Type != core.ControlError {
		t.Fatalf("expected error, got %v %v", msg, err)
	}
	ep, err := core.DecodeControlPayload[core.ControlErrorPayload](msg)
	if err != nil || ep.Code != "unsupported" {
		t.Fatalf("expected unsupported, got %+v %v", ep, err)
	}
	h.shutdown()
}
