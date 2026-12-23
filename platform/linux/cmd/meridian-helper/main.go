//go:build linux

// This helper is a prototype and must not be installed as a production VPN.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JinComputers/meridian-desktop/core"
	linux "github.com/JinComputers/meridian-desktop/platform/linux"
)

const maxHelperLogLines = 400

var safeAttemptPattern = regexp.MustCompile(`^transport-(timeout|refused|reset|other)-r([A-Z][0-9]{0,2}|unknown)-(udp|dtls|tcp|tls|relay)-p([0-9]{1,5})$`)

func safeAttempt(s string) bool {
	if safeRungFailure(s) {
		return true
	}
	m := safeAttemptPattern.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	p, err := strconv.Atoi(m[4])
	return err == nil && p >= 0 && p <= 65535 && strconv.Itoa(p) == m[4]
}

var safeRungFailurePattern = regexp.MustCompile(`^silent-(noise|auth)-(eof|reset|timeout|other)-r([A-Z][0-9]{0,2}|unknown)-(udp|dtls|tcp|tls|relay)-p([0-9]{1,5})$`)

func safeRungFailure(s string) bool {
	m := safeRungFailurePattern.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	p, err := strconv.Atoi(m[5])
	return err == nil && p >= 0 && p <= 65535 && strconv.Itoa(p) == m[5]
}

var safeRefusedDiagPattern = regexp.MustCompile(`^params-refused-c[0-9]{1,3}$`)

func safeFailure(s string) bool {
	if safeRungFailure(s) {
		return true
	}
	switch s {
	case core.FailureAPIUnavailable, core.FailureSystemDNSUnavailable,
		"api-refused", "api-incompatible", "api-invalid",
		"key", "journal", "snapshot", "ladder", "tun", "apply", "cleanup", "engine-start", "cancelled",
		"network", "refused", "resolve", "silent",
		"silent-noise-eof", "silent-noise-reset", "silent-noise-timeout", "silent-noise-other",
		"silent-auth-eof", "silent-auth-reset", "silent-auth-timeout", "silent-auth-other",
		"blocked", "blocked-nolinks", "blocked-linksdead", "blocked-captcha", "blocked-links", "blocked-relay", "unknown":
		return true
	default:
		return false
	}
}

func safeDiagnostic(s string) bool {
	if safeRungFailure(s) || safeRefusedDiagPattern.MatchString(s) {
		return true
	}
	switch s {
	case "system-dns-unavailable", "engine-start-empty",
		"params-unavailable", "params-incompatible", "params-error", "params-no-nodes", "params-invalid", "params-scope-mismatch",
		"key-missing", "journal-load", "journal-present", "journal-save", "journal-commit",
		"snapshot-tunnel-route", "snapshot-default-route", "snapshot-error",
		"ladder-build", "tun-create",
		"apply-nft", "apply-ip", "apply-resolvectl", "apply-direct", "apply-error",
		"disconnect-restore", "context-cancelled", "context-deadline", "connect-unknown":
		return true
	default:
		return false
	}
}

var safeWinnerPattern = regexp.MustCompile(`^[A-Z][0-9]{0,2}$`)

func safeWinner(s string) string {
	if safeWinnerPattern.MatchString(s) {
		return s
	}
	return ""
}

func sanitizeErrorMessage(msg string) string {
	switch {
	case strings.Contains(msg, "physical_route_tunnel"):
		return "Snapshot: physical_route_tunnel: системный туннель"
	case strings.Contains(msg, "FATAL_TIER_RELAY"):
		return "FATAL_TIER_RELAY"
	case strings.Contains(msg, "FATAL_POOL_FULL"):
		return "FATAL_POOL_FULL"
	case strings.Contains(msg, "FATAL_BOUND_OTHER"):
		return "FATAL_BOUND_OTHER"
	case strings.Contains(msg, "FATAL_AUTH"):
		return "FATAL_AUTH"
	case strings.Contains(msg, "FATAL_DEACTIVATED"):
		return "FATAL_DEACTIVATED"
	case strings.Contains(msg, "шлюз не ответил"):
		return "шлюз не ответил"
	default:
		return "Не удалось подключиться"
	}
}

type client struct {
	conn net.Conn
	mu   sync.Mutex
}

func (c *client) send(t core.ControlMessageType, p any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sendLocked(t, p)
}

// sendLocked requires c.mu and preserves ordering with state snapshots.
func (c *client) sendLocked(t core.ControlMessageType, p any) error {
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return core.WriteControlMessage(c.conn, t, p)
}

type helper struct {
	mu        sync.Mutex
	eventsMu  sync.Mutex
	logMu     sync.Mutex
	logs      []string
	clients   map[*client]bool
	cancel    context.CancelFunc
	done      chan struct{}
	state     core.ControlStatePayload
	lastError *core.ControlErrorPayload
	platform  *linux.Platform
	store     *core.Store
	enabled   bool
	closing   bool
	run       func(context.Context, core.ControlConnectPayload)
}

func (h *helper) addLog(line string) {
	line = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(line, "\r", " "), "\n", " "))
	if line == "" {
		return
	}
	if len(line) > 512 {
		line = line[:512]
	}
	entry := time.Now().Format("2006/01/02 15:04:05") + " " + line
	h.logMu.Lock()
	h.logs = append(h.logs, entry)
	if len(h.logs) > maxHelperLogLines {
		h.logs = append([]string(nil), h.logs[len(h.logs)-maxHelperLogLines:]...)
	}
	h.logMu.Unlock()
	fmt.Fprintln(os.Stderr, entry)
}

func (h *helper) snapshotLogs() []string {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	out := make([]string, len(h.logs))
	copy(out, h.logs)
	return out
}

// safeLogSink forwards only strictly allowlisted core ladder diagnostics.
type safeLogSink struct{ h *helper }

func (s *safeLogSink) Write(p []byte) (int, error) {
	for _, raw := range bytes.Split(p, []byte("\n")) {
		line := strings.TrimSpace(string(raw))
		if strings.HasPrefix(line, "лестница: ") {
			s.h.addLog(line)
		}
	}
	return len(p), nil
}

func (h *helper) broadcast(t core.ControlMessageType, p any) error {
	// Keep concurrent event deliveries in the same order as state updates.
	h.eventsMu.Lock()
	defer h.eventsMu.Unlock()
	// Raw diagnostics can contain secrets; retain only allowlisted categories.
	if t == core.ControlEvent {
		if ev, ok := p.(core.EngineEvent); ok {
			if line, safe := core.SanitizeLadderEvent(ev); safe {
				h.addLog(line)
			}
		}
		return nil
	}
	if t == core.ControlState {
		if st, ok := p.(core.ControlStatePayload); ok {
			if st.Connected {
				mtu := 0
				if st.TunnelInfo != nil {
					mtu = int(st.TunnelInfo.MTU)
				}
				h.addLog(fmt.Sprintf("состояние: подключено (winner=%s, mtu=%d, reconnects=%d)", safeWinner(st.Winner), mtu, st.Reconnects))
			} else {
				h.addLog(fmt.Sprintf("состояние: отключено (reconnects=%d)", st.Reconnects))
			}
		}
	} else if t == core.ControlReconnecting {
		if rp, ok := p.(core.ControlReconnectingPayload); ok {
			h.addLog(fmt.Sprintf("состояние: переподключение (попытка %d)", rp.Attempt))
		}
	}
	if t == core.ControlError {
		failure := ""
		diagnostic := ""
		attempts := ""
		message := "Не удалось подключиться"
		if original, ok := p.(core.ControlErrorPayload); ok {
			var good []string
			for _, item := range strings.Split(original.Attempts, "\n") {
				if len(good) < 32 && safeAttempt(item) {
					good = append(good, item)
				}
			}
			attempts = strings.Join(good, "\n")
			if safeDiagnostic(original.Diagnostic) {
				diagnostic = original.Diagnostic
			}
			if safeFailure(original.Failure) {
				failure = original.Failure
			}
			message = sanitizeErrorMessage(original.Message)
		}
		code := core.ControlErrConnectFailed
		if h.store != nil {
			state, err := h.store.Load()
			if err != nil || state != nil {
				code = "cleanup_failed"
			}
		}
		h.addLog(fmt.Sprintf("ошибка: code=%s failure=%s diag=%s attempts=%q", code, failure, diagnostic, strings.ReplaceAll(attempts, "\n", "; ")))
		p = core.ControlErrorPayload{Code: code, Message: message, Failure: failure, Diagnostic: diagnostic, Attempts: attempts}
	}
	h.mu.Lock()
	if t == core.ControlState {
		if state, ok := p.(core.ControlStatePayload); ok {
			h.state = state
			h.lastError = nil
		}
	} else if t == core.ControlError {
		if e, ok := p.(core.ControlErrorPayload); ok {
			h.state = core.ControlStatePayload{}
			h.lastError = &e
		}
	}
	cs := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		cs = append(cs, c)
	}
	h.mu.Unlock()
	for _, c := range cs {
		_ = c.send(t, p)
	}
	return nil
}

// sendSnapshot returns the latest error instead of stale Connected state.
// Reserve the client write lock before releasing h.mu so an older snapshot
// cannot be written after a newer broadcast.
func (h *helper) sendSnapshot(c *client) error {
	h.mu.Lock()
	c.mu.Lock()
	var typ core.ControlMessageType = core.ControlState
	var payload any = h.state
	if h.lastError != nil {
		typ, payload = core.ControlError, *h.lastError
	}
	h.mu.Unlock()
	defer c.mu.Unlock()
	return c.sendLocked(typ, payload)
}

func (h *helper) serve(n net.Conn, uid uint32) {
	defer n.Close()
	if linux.VerifyPeer(n, uid) != nil {
		return
	}
	_ = n.SetDeadline(time.Now().Add(5 * time.Second))
	if core.PerformControlHelloAsServer(n) != nil {
		return
	}
	_ = n.SetDeadline(time.Time{})
	c := &client{conn: n}
	h.mu.Lock()
	if h.closing || len(h.clients) >= 16 {
		h.mu.Unlock()
		return
	}
	h.clients[c] = true
	h.mu.Unlock()
	h.addLog("интерфейс подключился к каналу помощника")
	defer func() {
		h.mu.Lock()
		delete(h.clients, c)
		h.mu.Unlock()
		h.addLog("интерфейс отключился от канала помощника")
	}()
	_ = h.sendSnapshot(c)
	for {
		env, err := core.ReadControlMessage(n)
		if err != nil {
			return
		}
		switch env.Type {
		case core.ControlStatusQuery:
			_ = h.sendSnapshot(c)
		case core.ControlLogsQuery:
			// Report only sanitized helper log entries and fixed categories.
			lines := h.snapshotLogs()
			if len(lines) == 0 {
				lines = []string{"Записей в журнале помощника пока нет."}
			}
			h.mu.Lock()
			failure := ""
			diagnostic := ""
			attempts := ""
			if h.lastError != nil {
				failure = h.lastError.Failure
				diagnostic = h.lastError.Diagnostic
				attempts = h.lastError.Attempts
			}
			h.mu.Unlock()
			if safeRungFailure(failure) {
				lines = append(lines, "Выбранная ошибка обмена (локальная ступень): "+failure)
			} else if safeRungFailure(diagnostic) {
				lines = append(lines, "Выбранная ошибка обмена (локальная ступень): "+diagnostic)
			} else if safeDiagnostic(diagnostic) {
				lines = append(lines, "Диагностика этапа: "+diagnostic)
			}
			for _, item := range strings.Split(attempts, "\n") {
				if safeAttempt(item) {
					lines = append(lines, "Попытка (локальная ступень): "+item)
				}
			}
			if safeFailure(failure) {
				lines = append(lines, "Последняя категория ошибки: "+failure)
			}
			_ = c.send(core.ControlLogs, core.ControlLogsPayload{Lines: lines})
		case core.ControlDisconnect:
			h.addLog("запрос отключения от интерфейса")
			h.mu.Lock()
			cancel := h.cancel
			h.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		case core.ControlConnect:
			if !h.enabled {
				h.addLog("подключение отклонено: not_ready")
				_ = c.send(core.ControlError, core.ControlErrorPayload{Code: "not_ready", Message: "Linux-клиент ещё не прошёл проверку безопасности"})
				continue
			}
			payload, err := core.DecodeControlPayload[core.ControlConnectPayload](env)
			if err != nil {
				h.addLog("подключение отклонено: bad_request")
				_ = c.send(core.ControlError, core.ControlErrorPayload{Code: "bad_request", Message: "Некорректный запрос"})
				continue
			}
			if len(payload.TunnelApps) > 0 || payload.PartnerRouting {
				h.addLog("подключение отклонено: unsupported")
				_ = c.send(core.ControlError, core.ControlErrorPayload{Code: "unsupported", Message: "Режим не поддерживается"})
				continue
			}
			h.mu.Lock()
			if h.cancel != nil || h.closing {
				h.mu.Unlock()
				h.addLog("подключение отклонено: already_running")
				_ = c.send(core.ControlError, core.ControlErrorPayload{Code: core.ControlErrAlreadyRunning, Message: "Уже подключается"})
				continue
			}
			ctx, cancel := context.WithCancel(context.Background())
			h.cancel = cancel
			done := make(chan struct{})
			h.done = done
			h.mu.Unlock()
			h.addLog(fmt.Sprintf("запрос подключения принят (tunnel_only=%t, tunnel_domains=%d, direct_domains=%d, ru_direct=%t, mode=%d, vk_хешей=%d, dion_комнат=%d)", payload.TunnelOnly, len(payload.TunnelDomains), len(payload.DirectDomains), payload.RUDirect, payload.Ladder.Mode, len(payload.Ladder.Hashes), len(payload.DionRooms)))
			go func() {
				defer cancel()
				h.run(ctx, payload)
				h.mu.Lock()
				h.cancel = nil
				close(done)
				h.mu.Unlock()
			}()
		default:
			_ = c.send(core.ControlError, core.ControlErrorPayload{Code: "unsupported", Message: "Команда не поддерживается"})
		}
	}
}

// shutdown blocks until the session function has returned, including its
// cleanup. No handler can start a new session once closing is set.
func (h *helper) shutdown() {
	h.mu.Lock()
	h.closing = true
	cancel, done := h.cancel, h.done
	for c := range h.clients {
		_ = c.conn.Close()
	}
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (h *helper) runSession(ctx context.Context, payload core.ControlConnectPayload) {
	opts := payload.ConnectOptions()
	opts.TunnelDNS = []string{"1.1.1.1", "8.8.8.8"}
	opts.ParamsCache = &core.ParamsCache{Dir: "/run/meridian/params-cache"}
	env := map[string]string{"device_id": opts.DeviceID, "platform": "linux", "app_version": "experimental", "app_code": "0"}
	cfg := core.ParamsConfig{Protector: h.platform.Protector(), Envelope: env}
	opts.ParamsViaTunnel = core.NewParamsClient(core.ParamsConfig{Addresses: core.TunnelParamsAddresses(), Envelope: env})
	h.addLog("сеанс: запуск подключения (fallback_api=true, params_cache=true)")
	err := core.RunControlConnect(ctx, h.store, h.platform, core.RealEngine{}, core.NewParamsRaceWithFallback(cfg), opts, h.broadcast)
	h.addLog(fmt.Sprintf("сеанс: завершён (ошибка=%t)", err != nil))
}

func main() {
	uid := flag.Uint("uid", 0, "UID единственного пользователя")
	enabled := flag.Bool("enable-unverified-network", false, "разрешить экспериментальное подключение (только для изолированного стенда)")
	recoverNetwork := flag.Bool("recover-network", false, "явно восстановить сеть после сбоя и вернуть обычный доступ")
	flag.Parse()
	if !*recoverNetwork && (*uid == 0 || uint64(*uid) >= uint64(^uint32(0))) {
		fmt.Fprintln(os.Stderr, "укажите непустой UID пользователя")
		os.Exit(1)
	}
	lock, err := linux.AcquireHelperLock()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer lock.Close()
	if *recoverNetwork {
		if err := linux.RecoverJournal(context.Background(), linux.NewPlatform(nil)); err != nil {
			fmt.Fprintln(os.Stderr, "Восстановление сети не завершено:", err)
			os.Exit(1)
		}
		fmt.Println("Восстановление сети завершено")
		return
	}
	h := &helper{clients: map[*client]bool{}, platform: linux.NewPlatform(nil), store: &core.Store{Path: "/run/meridian/state.json"}, enabled: *enabled}
	h.run = h.runSession
	h.platform.SetLogger(func(format string, args ...any) { h.addLog(fmt.Sprintf(format, args...)) })
	core.LadderDiagnostics = true
	log.SetFlags(0)
	log.SetOutput(&safeLogSink{h: h})
	h.addLog(fmt.Sprintf("помощник запущен (enable_network=%t)", *enabled))
	if st, err := h.store.Load(); err != nil || st != nil {
		fmt.Fprintln(os.Stderr, "обнаружен журнал или ошибка чтения; требуется ручная проверка")
		os.Exit(1)
	}
	l, err := linux.ListenControl(uint32(*uid))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer l.Close()
	defer h.shutdown()
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(ch)
	go func() { <-ch; _ = l.Close() }()
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go h.serve(c, uint32(*uid))
	}
}
