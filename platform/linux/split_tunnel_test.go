//go:build linux

package linux

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JinComputers/meridian-desktop/core"
	"golang.org/x/net/dns/dnsmessage"
	"golang.zx2c4.com/wireguard/tun"
)

type fakeTunDevice struct {
	mu      sync.Mutex
	written [][]byte
	closed  bool
}

func (d *fakeTunDevice) File() *os.File { return nil }
func (d *fakeTunDevice) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	return 0, os.ErrClosed
}
func (d *fakeTunDevice) Write(bufs [][]byte, offset int) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, b := range bufs {
		cp := append([]byte(nil), b[offset:]...)
		d.written = append(d.written, cp)
	}
	return len(bufs), nil
}
func (d *fakeTunDevice) Flush() error            { return nil }
func (d *fakeTunDevice) MTU() (int, error)       { return 1200, nil }
func (d *fakeTunDevice) Name() (string, error)   { return "meridian0", nil }
func (d *fakeTunDevice) Events() <-chan tun.Event { return nil }
func (d *fakeTunDevice) Close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	return nil
}
func (d *fakeTunDevice) BatchSize() int { return 1 }

func buildDNSReplyPacket(srcIP [4]byte, qname string, ansName string, ansIP [4]byte) []byte {
	var b dnsmessage.Builder
	b = dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 0x1234, Response: true, RCode: dnsmessage.RCodeSuccess})
	_ = b.StartQuestions()
	_ = b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(qname), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	_ = b.StartAnswers()
	_ = b.AResource(dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(ansName), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60}, dnsmessage.AResource{A: ansIP})
	dnsPayload, _ := b.Finish()

	totalLen := 20 + 8 + len(dnsPayload)
	pkt := make([]byte, 2+totalLen)
	binary.BigEndian.PutUint16(pkt[:2], uint16(totalLen))
	ipHdr := pkt[2:]
	ipHdr[0] = 0x45
	binary.BigEndian.PutUint16(ipHdr[2:4], uint16(totalLen))
	ipHdr[8] = 64
	ipHdr[9] = 17 // UDP
	copy(ipHdr[12:16], srcIP[:])
	copy(ipHdr[16:20], []byte{10, 77, 77, 2})
	binary.BigEndian.PutUint16(ipHdr[20:22], 53)
	binary.BigEndian.PutUint16(ipHdr[22:24], 41234)
	binary.BigEndian.PutUint16(ipHdr[24:26], uint16(8+len(dnsPayload)))
	copy(ipHdr[28:], dnsPayload)
	return pkt
}

func TestApplyTunnelOnlyNoDefaultRouteAndRoutesEntries(t *testing.T) {
	f := &fakeRunner{}
	p := NewPlatform(f)
	p.protector.mark = 42
	p.lookupIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		switch host {
		case "youtube.com":
			return []netip.Addr{netip.MustParseAddr("142.250.74.46")}, nil
		default:
			return nil, errors.New("nxdomain")
		}
	}
	var logs []string
	p.SetLogger(func(format string, args ...any) {
		logs = append(logs, format)
	})

	dev := &fakeTunDevice{}
	tf := newTunFlow(dev, 1200)
	st := &core.State{PhysicalInterface: "eth0", PhysicalGateway: "192.0.2.1"}
	entries := []string{"youtube.com", "unresolved.invalid", "91.108.4.0/22", "127.0.0.1", "192.168.1.5"}
	err := p.ApplyTunnelOnly(context.Background(), st, tf, core.TunnelInfo{IP: "10.77.77.2", PrefixLen: 16, MTU: 1200}, entries, func() error { return nil })
	if err != nil {
		t.Fatalf("ApplyTunnelOnly: %v", err)
	}
	if st.FullTunnelSet {
		t.Fatal("black mode must not set FullTunnelSet")
	}
	if !st.TunnelDNSSet {
		t.Fatal("TunnelDNSSet must be true")
	}
	if strings.Contains(f.input, "counter drop\n") && strings.Contains(f.input, "meta mark") {
		t.Fatalf("black mode firewall must not drop direct IPv4: %s", f.input)
	}
	if !strings.Contains(f.input, "meta nfproto ipv6 counter drop") {
		t.Fatalf("black mode must still block IPv6 leaks: %s", f.input)
	}
	joined := strings.Join(f.calls, "\n")
	if strings.Contains(joined, "0.0.0.0/1") || strings.Contains(joined, "128.0.0.0/1") {
		t.Fatalf("black mode added default tunnel routes: %s", joined)
	}
	for _, want := range []string{
		"route replace 1.1.1.1/32 dev meridian0",
		"route replace 8.8.8.8/32 dev meridian0",
		"route replace 91.108.4.0/22 dev meridian0",
		"route replace 142.250.74.46/32 dev meridian0",
		"dns meridian0 1.1.1.1 8.8.8.8",
		"domain meridian0 ~.",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
	for _, forbidden := range []string{"127.0.0.1/32 dev", "192.168.1.5/32 dev", "unresolved.invalid"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("unexpected %q in %s", forbidden, joined)
		}
	}
	if len(logs) == 0 {
		t.Fatal("expected stub/unresolved warnings in log")
	}

	// Verify inbound DNS packet from tunnel DNS routes subdomain before WriteBatch finishes.
	pkt := buildDNSReplyPacket([4]byte{1, 1, 1, 1}, "rr1.googlevideo.com.", "rr1.googlevideo.com.", [4]byte{142, 250, 1, 2})
	// Reconfigure matcher to include googlevideo.com as in DefaultBlackRoutes.
	to := p.getTunnelOnly()
	to.matcher = core.NewDomainMatcher([]string{"googlevideo.com"})
	if !tf.WriteBatch(pkt) {
		t.Fatal("WriteBatch returned false")
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "route replace 142.250.1.2/32 dev meridian0") {
		t.Fatalf("inbound DNS response did not install tunnel route: %v", f.calls)
	}
	// Stub IP in DNS answer must be skipped, not routed.
	stubPkt := buildDNSReplyPacket([4]byte{1, 1, 1, 1}, "sub.googlevideo.com.", "sub.googlevideo.com.", [4]byte{127, 0, 0, 1})
	if !tf.WriteBatch(stubPkt) {
		t.Fatal("WriteBatch stub returned false")
	}
	if strings.Contains(strings.Join(f.calls, "\n"), "127.0.0.1/32 dev") {
		t.Fatal("stub IP from DNS packet was routed")
	}
}

func TestApplyTunnelOnlyFailsOnlyWhenZeroRoutesSucceeded(t *testing.T) {
	f := &fakeRunner{}
	p := NewPlatform(f)
	p.protector.mark = 42
	p.lookupIP = func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("0.0.0.0")}, nil
	}
	dev := &fakeTunDevice{}
	tf := newTunFlow(dev, 1200)
	st := &core.State{PhysicalInterface: "eth0", PhysicalGateway: "192.0.2.1"}

	err := p.ApplyTunnelOnly(context.Background(), st, tf, core.TunnelInfo{IP: "10.77.77.2", PrefixLen: 16, MTU: 1200}, []string{"onlystub.example", "192.168.1.1"}, func() error { return nil })
	if err == nil {
		t.Fatal("expected error when non-empty list yields zero routable targets")
	}

	// Empty list is valid in black mode (routes only TunnelDNS).
	if err := p.ApplyTunnelOnly(context.Background(), st, tf, core.TunnelInfo{IP: "10.77.77.2", PrefixLen: 16, MTU: 1200}, nil, func() error { return nil }); err != nil {
		t.Fatalf("empty black list must succeed: %v", err)
	}
}

func TestApplyDirectAndRestoreCleansRoutes(t *testing.T) {
	f := &fakeRunner{
		links:  `[]`,
		tables: `{"nftables":[]}`,
		routes: map[string]string{
			"198.51.100.10/32": `[{"dst":"198.51.100.10"}]`,
			"203.0.113.0/24":   `[{"dst":"203.0.113.0/24"}]`,
		},
	}
	p := NewPlatform(f)
	p.protector.mark = 99
	p.lookupIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "direct.example" {
			return []netip.Addr{netip.MustParseAddr("198.51.100.10"), netip.MustParseAddr("127.0.0.1")}, nil
		}
		return nil, errors.New("nxdomain")
	}
	dev := &fakeTunDevice{}
	tf := newTunFlow(dev, 1200)
	st := &core.State{PhysicalInterface: "eth0", PhysicalGateway: "192.0.2.1"}
	commit := func() error { return nil }

	if err := p.Apply(context.Background(), st, tf, core.TunnelInfo{IP: "10.77.77.2", PrefixLen: 16, MTU: 1200}, commit); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !strings.Contains(f.input, "direct_v4") {
		t.Fatalf("Apply missing direct_v4 nft set: %s", f.input)
	}

	domains := []string{"direct.example", "203.0.113.0/24", "1.1.1.1", "mail.ru"}
	if err := p.ApplyDirect(context.Background(), st, domains, commit); err != nil {
		t.Fatalf("ApplyDirect: %v", err)
	}
	joined := strings.Join(f.calls, "\n")
	for _, want := range []string{
		"route replace 203.0.113.0/24 via 192.0.2.1 dev eth0",
		"route replace 198.51.100.10/32 via 192.0.2.1 dev eth0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
	// TunnelDNS 1.1.1.1 and stub 127.0.0.1 must never be added to direct bypasses.
	for _, raw := range st.ExceptionTargets {
		if strings.HasPrefix(raw, "1.1.1.1") || strings.HasPrefix(raw, "127.0.0.1") {
			t.Fatalf("forbidden direct target %q", raw)
		}
	}

	// Verify DNS hook for RUDirect root (mail.ru -> bypass) vs non-listed domain (youtube.com -> stays in tunnel).
	f.calls = nil
	if !tf.WriteBatch(buildDNSReplyPacket([4]byte{1, 1, 1, 1}, "e.mail.ru.", "e.mail.ru.", [4]byte{94, 100, 180, 10})) {
		t.Fatal("WriteBatch mail.ru failed")
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "route replace 94.100.180.10/32 via 192.0.2.1 dev eth0") {
		t.Fatalf("RUDirect root DNS answer did not add direct route: %v", f.calls)
	}

	f.calls = nil
	if !tf.WriteBatch(buildDNSReplyPacket([4]byte{1, 1, 1, 1}, "youtube.com.", "youtube.com.", [4]byte{142, 250, 74, 46})) {
		t.Fatal("WriteBatch youtube.com failed")
	}
	if strings.Contains(strings.Join(f.calls, "\n"), "142.250.74.46") {
		t.Fatalf("RUDirect exclusion youtube.com was wrongly routed direct: %v", f.calls)
	}

	if err := p.Restore(context.Background(), st); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restoreCalls := strings.Join(f.calls, "\n")
	for _, want := range []string{"route del 198.51.100.10/32", "route del 203.0.113.0/24"} {
		if !strings.Contains(restoreCalls, want) {
			t.Fatalf("Restore missing %q in %s", want, restoreCalls)
		}
	}
}

func TestRecoverJournalValidatesDirectTargets(t *testing.T) {
	d, s := recoveryStore(t)
	st := labRecoveryState()
	st.DirectDNSSet = true
	st.ExceptionTargets = []string{"198.51.100.10/32"}
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	f := &fakeRunner{
		links:  "[]",
		tables: `{"nftables":[]}`,
		routes: map[string]string{"198.51.100.10/32": `[{"dst":"198.51.100.10"}]`},
	}
	if err := recoverJournalAt(context.Background(), d, NewPlatform(f)); err != nil {
		t.Fatalf("valid direct targets rejected: %v", err)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "route del 198.51.100.10/32") {
		t.Fatalf("recovery did not remove exception route: %v", f.calls)
	}

	// Malformed target in ExceptionTargets must be refused.
	st.ExceptionTargets = []string{"not-an-ip;rm -rf"}
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	if err := recoverJournalAt(context.Background(), d, NewPlatform(f)); err == nil {
		t.Fatal("malformed exception target was accepted")
	}
	_ = s.Remove()
}

func TestApplyTunnelOnlyDefaultListIncludesTelegramCIDRs(t *testing.T) {
	entries := core.DefaultTunnelDomains()
	f := &fakeRunner{}
	p := NewPlatform(f)
	p.protector.mark = 11
	p.lookupIP = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "telegram.org" {
			return []netip.Addr{netip.MustParseAddr("149.154.167.99")}, nil
		}
		return nil, errors.New("offline")
	}
	dev := &fakeTunDevice{}
	tf := newTunFlow(dev, 1200)
	st := &core.State{PhysicalInterface: "eth0", PhysicalGateway: "192.0.2.1"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.ApplyTunnelOnly(ctx, st, tf, core.TunnelInfo{IP: "10.77.77.2", PrefixLen: 16, MTU: 1200}, entries, func() error { return nil }); err != nil {
		t.Fatalf("ApplyTunnelOnly with DefaultTunnelDomains: %v", err)
	}
	joined := strings.Join(f.calls, "\n")
	for _, cidr := range []string{"91.108.4.0/22", "149.154.160.0/20", "185.76.151.0/24"} {
		if !strings.Contains(joined, "route replace "+cidr+" dev meridian0") {
			t.Fatalf("missing Telegram CIDR %s", cidr)
		}
	}
}
