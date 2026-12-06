package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

// authReadFailure contains only an allowlisted stage and error class; the
// underlying transport error can include addresses and is never retained.
type authReadFailure struct{ stage, category string }

// rungFailure retains only a bounded local ladder label and transport, never
// candidate host, SNI, VK links, credentials or the underlying error text.
type rungFailure struct {
	err              error
	label, transport string
	port             int32
}

func (e *rungFailure) Error() string { return "gateway response unavailable" }
func (e *rungFailure) Unwrap() error { return e.err }

func rungParts(c candidate) (string, string, int32) {
	label := "unknown"
	if len(c.name) == 1 && c.name[0] >= 'A' && c.name[0] <= 'Z' {
		label = c.name
	}
	transport := "udp"
	if c.isRelay {
		transport = "relay"
	} else if c.transport == transTCP {
		transport = "tcp"
	} else if c.transport == transTLS {
		transport = "tls"
	} else if c.useDTLS {
		transport = "dtls"
	}
	port := c.port
	if port < 1 || port > 65535 {
		port = 0
	}
	return label, transport, port
}

func annotateRung(err error, c candidate) error {
	if !errors.Is(err, errAuthSilent) {
		return err
	}
	label, transport, port := rungParts(c)
	return &rungFailure{err: err, label: label, transport: transport, port: port}
}

func (e *authReadFailure) Error() string { return "gateway response unavailable" }
func (e *authReadFailure) Unwrap() error { return errAuthSilent }

func classifyAuthRead(stage string, err error) error {
	category := "other"
	var nerr net.Error
	switch {
	case errors.Is(err, io.EOF):
		category = "eof"
	case errors.Is(err, syscall.ECONNRESET):
		category = "reset"
	case errors.As(err, &nerr) && nerr.Timeout():
		category = "timeout"
	}
	return &authReadFailure{stage: stage, category: category}
}

func silentCategory(err error) string {
	var e *authReadFailure
	if errors.As(err, &e) && (e.stage == "noise" || e.stage == "auth") {
		base := "silent-" + e.stage + "-" + e.category
		var rung *rungFailure
		if errors.As(err, &rung) {
			return fmt.Sprintf("%s-r%s-%s-p%d", base, rung.label, rung.transport, rung.port)
		}
		return base
	}
	return FailSilent
}

// FailureDiagnostic returns a bounded description of a selected exchange
// failure, independently of the overall ladder classification. In particular,
// a missing relay link must not erase evidence from a direct Noise attempt.
func FailureDiagnostic(err error) string {
	var read *authReadFailure
	var rung *rungFailure
	if errors.As(err, &read) && errors.As(err, &rung) {
		return silentCategory(err)
	}
	return ""
}

// attemptCollector stores only bounded categories, never error strings or addresses.
type attemptCollector struct {
	mu    sync.Mutex
	items []string
}

func (a *attemptCollector) add(c candidate, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	var ae *authReadFailure
	category := "transport-other"
	switch {
	case errors.As(err, &ae):
		if (ae.stage != "noise" && ae.stage != "auth") || (ae.category != "eof" && ae.category != "reset" && ae.category != "timeout" && ae.category != "other") {
			return
		}
		category = "silent-" + ae.stage + "-" + ae.category
	case errors.Is(err, context.DeadlineExceeded):
		category = "transport-timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		category = "transport-refused"
	case errors.Is(err, syscall.ECONNRESET):
		category = "transport-reset"
	default:
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			category = "transport-timeout"
		}
	}
	label, transport, port := rungParts(c)
	value := fmt.Sprintf("%s-r%s-%s-p%d", category, label, transport, port)
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, old := range a.items {
		if old == value {
			return
		}
	}
	if len(a.items) < 32 {
		a.items = append(a.items, value)
	}
}
func (a *attemptCollector) snapshot() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.items, "\n")
}

type attemptReportError struct {
	err    error
	report string
}

func (e *attemptReportError) Error() string { return e.err.Error() }
func (e *attemptReportError) Unwrap() error { return e.err }

// AttemptDiagnostics returns only locally generated bounded diagnostic codes.
func AttemptDiagnostics(err error) string {
	var e *attemptReportError
	if errors.As(err, &e) {
		return e.report
	}
	return ""
}

// ПРИЧИНА ОТКАЗА ПОДКЛЮЧЕНИЯ — ОДНИМ КОДОМ, ДЛЯ ЧЕЛОВЕКА.
//
// Текст ошибки Connect говорит, КАК упала последняя ступень. Человеку нужно
// другое: ЧТО ему сделать. Самый частый случай — сеть с белыми списками:
// прямой путь до сервера закрыт, а запасной через VK-звонки не настроен.
// По тексту последней ошибки этого не видно (там «шлюз не ответил» от
// ступени без DTLS или «хеши VK не заданы»), а видно по уликам всей
// лестницы: дошла ли хоть одна прямая ступень до сервера и чем кончился
// релей.
//
// Код, а не текст: слова для человека — дело платформы (свой язык, свои
// названия экранов). Коды стабильны, новые только добавляются.
const (
	// FailNone — последний Connect удался или ещё не звался.
	FailNone = ""
	// FailNetwork — сеть сменилась во время подъёма.
	FailNetwork = "network"
	// FailRefused — сервер ответил отказом (FATAL_*): ключ, пул, отключён.
	// Текст ошибки Connect сам называет причину.
	FailRefused = "refused"
	// FailResolve — адрес сервера по имени узнать не удалось.
	FailResolve = "resolve"
	// FailSilent — сервер виден, но на AUTH промолчал: ключ ему незнаком
	// (свежий или удалённый).
	FailSilent = "silent"
	// FailBlocked — до сервера напрямую не дошли, релея в лестнице нет
	// (режим «только прямой» или релей выключен службой).
	FailBlocked = "blocked"
	// FailBlockedNoLinks — до сервера напрямую не дошли, а ссылок на
	// VK-звонки нет ни одной. Белые списки без запасного пути.
	FailBlockedNoLinks = "blocked-nolinks"
	// FailBlockedLinksDead — прямого нет, все ссылки на звонки мёртвые.
	FailBlockedLinksDead = "blocked-linksdead"
	// FailBlockedCaptcha — прямого нет, годные ссылки упёрлись в капчу VK.
	FailBlockedCaptcha = "blocked-captcha"
	// FailBlockedLinks — прямого нет, ссылки есть, но VK кредов не дал
	// (не ответил за срок, сбоил, релея не выдал).
	FailBlockedLinks = "blocked-links"
	// FailBlockedRelay — прямого нет, креды VK получены, но сам релей не
	// поднялся (аллокация, немой путь).
	FailBlockedRelay = "blocked-relay"
	// FailUnknown — ничего из перечисленного.
	FailUnknown = "unknown"
)

var lastFailure atomic.Value // string

// FailureKind — причина отказа ПОСЛЕДНЕГО Connect, один из кодов Fail*.
// Пусто после удачного Connect. Спрашивать сразу после того, как Connect
// вернул ошибку.
func FailureKind() string {
	v, _ := lastFailure.Load().(string)
	return v
}

func setFailure(kind string) { lastFailure.Store(kind) }

// failureKind разбирает улики сессии после неудачной лестницы.
//
// «ДОШЛИ ДО СЕРВЕРА» — только по рукопожатию, которое подделать нельзя
// (DTLS со сверкой отпечатка, пиновленный TLS). Ступень без DTLS «готова
// сразу» и на закрытой сети падает на молчании AUTH — ровно так же, как на
// незнакомом ключе, поэтому одно молчание сервер видимым не делает.
func (s *session) failureKind(err error) string {
	switch {
	case errors.Is(err, errNetworkGone):
		return FailNetwork
	case fatalForLadder(err):
		return FailRefused
	// Отказ по тарифу лестницу не рвёт, но если до успеха так и не дошли —
	// причина в нём, а не в сети: человек увидит текст про тариф, а не
	// «сервер недоступен из этой сети».
	case errors.Is(err, errTierRelay),
		s.relayErr != nil && errors.Is(s.relayErr, errTierRelay):
		return FailRefused
	}

	// Через релей сервер промолчал на AUTH — путь до него был, дело в ключе.
	if s.relayErr != nil && errors.Is(s.relayErr, errAuthSilent) {
		return silentCategory(s.relayErr)
	}

	if s.reached.Load() {
		if errors.Is(err, errAuthSilent) {
			return silentCategory(err)
		}
		return FailUnknown
	}

	if !s.hadRelay {
		return FailBlocked
	}
	re := s.relayErr
	switch {
	case re == nil:
		return FailBlockedRelay
	case errors.Is(re, errVKNoHashes), errors.Is(re, errRelayNoCreds):
		return FailBlockedNoLinks
	case errors.Is(re, errVKCaptcha):
		return FailBlockedCaptcha
	case errors.Is(re, errVKDead):
		return FailBlockedLinksDead
	case errors.Is(re, errVKAllFailed):
		return FailBlockedLinks
	}
	return FailBlockedRelay
}
