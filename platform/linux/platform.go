//go:build linux

// Package linux implements an experimental platform integration.
package linux

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JinComputers/meridian-desktop/core"
	"golang.org/x/sys/unix"
)

const (
	ip         = "/usr/sbin/ip"
	resolvectl = "/usr/bin/resolvectl"
	nft        = "/usr/sbin/nft"

	lookupTimeout    = 5 * time.Second
	lookupWorkers    = 8
)

var tunnelDNS = []string{"1.1.1.1", "8.8.8.8"}

var tunnelDNSAddrs = map[netip.Addr]bool{
	netip.MustParseAddr("1.1.1.1"): true,
	netip.MustParseAddr("8.8.8.8"): true,
}

func isTunnelDNS(a netip.Addr) bool {
	return tunnelDNSAddrs[a.Unmap()]
}

type Platform struct {
	run       core.CommandRunner
	protector socketProtector

	logMu sync.Mutex
	logf  func(string, ...any)

	activeTunMu sync.Mutex
	activeTun   *TunFlow

	directMu      sync.Mutex
	direct        *directState
	journalSt     *core.State
	journalCommit func() error
	directHave    map[netip.Prefix]bool

	tunnelOnlyMu sync.Mutex
	tunnelOnly   *tunnelOnlyState

	lookupIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type socketProtector struct {
	mu          sync.RWMutex
	iface       string
	mark        uint32
	excludeHost func(string)
}

func (p *socketProtector) Protect(fd int32) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.iface != "" && p.mark != 0 && unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, p.iface) == nil && unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, int(p.mark)) == nil
}

func (p *socketProtector) ExcludeHost(host string) {
	if p.excludeHost != nil {
		p.excludeHost(host)
	}
}

func NewPlatform(run core.CommandRunner) *Platform {
	if run == nil {
		run = core.ExecRunner{}
	}
	p := &Platform{
		run:        run,
		directHave: map[netip.Prefix]bool{},
		lookupIP:   net.DefaultResolver.LookupNetIP,
	}
	p.protector.excludeHost = p.excludeHost
	return p
}

func (p *Platform) SetLogger(fn func(string, ...any)) {
	p.logMu.Lock()
	p.logf = fn
	p.logMu.Unlock()
}

func (p *Platform) log(format string, args ...any) {
	p.logMu.Lock()
	fn := p.logf
	p.logMu.Unlock()
	if fn != nil {
		fn(format, args...)
	}
}

func (p *Platform) Protector() core.Protector { return &p.protector }

func (p *Platform) AttachJournal(st *core.State, commit func() error) {
	p.directMu.Lock()
	p.journalSt = st
	p.journalCommit = commit
	p.directHave = map[netip.Prefix]bool{}
	if st != nil {
		for _, raw := range st.ExceptionTargets {
			if pfx, ok := parseRouteTarget(raw); ok {
				p.directHave[pfx] = true
			}
		}
	}
	p.directMu.Unlock()
}

func (p *Platform) NewTun(name string, mtu int) (core.Tun, error) { return NewTunFlow(name, mtu) }

func (p *Platform) setActiveTun(t core.Tun) {
	tf, _ := t.(*TunFlow)
	p.activeTunMu.Lock()
	p.activeTun = tf
	p.activeTunMu.Unlock()
}

func (p *Platform) getActiveTun() *TunFlow {
	p.activeTunMu.Lock()
	tf := p.activeTun
	p.activeTunMu.Unlock()
	return tf
}

func (p *Platform) Snapshot(ctx context.Context, st *core.State) error {
	out, err := p.run.Run(ctx, ip, "-j", "-4", "route", "show", "default")
	if err != nil {
		return err
	}
	var routes []struct {
		Dev     string `json:"dev"`
		Gateway string `json:"gateway"`
	}
	if err = json.Unmarshal([]byte(out), &routes); err != nil {
		return err
	}
	if len(routes) != 1 || routes[0].Dev == "" {
		return errors.New("Linux: expected exactly one IPv4 default route")
	}
	if _, err = p.run.Run(ctx, resolvectl, "status"); err != nil {
		return fmt.Errorf("%w: systemd-resolved unavailable", core.ErrSystemDNSUnavailable)
	}
	resolvConf, err := os.ReadFile("/etc/resolv.conf")
	if err != nil {
		return fmt.Errorf("%w: cannot read system DNS configuration", core.ErrSystemDNSUnavailable)
	}
	if !usesResolvedStub(string(resolvConf)) {
		return fmt.Errorf("%w: systemd-resolved stub is not the sole resolver", core.ErrSystemDNSUnavailable)
	}
	var markBytes [4]byte
	if _, err = rand.Read(markBytes[:]); err != nil {
		return err
	}
	mark := binary.BigEndian.Uint32(markBytes[:])
	if mark == 0 {
		return errors.New("Linux: invalid socket mark")
	}
	st.PhysicalInterface = routes[0].Dev
	st.PhysicalGateway = routes[0].Gateway
	p.protector.mu.Lock()
	p.protector.iface = routes[0].Dev
	p.protector.mark = mark
	p.protector.mu.Unlock()
	return nil
}

// Require the local resolved stub exclusively; another configured resolver can
// bypass per-link tunnel DNS. This is a point-in-time check, not a monitor.
func usesResolvedStub(conf string) bool {
	count := 0
	for _, line := range strings.Split(conf, "\n") {
		fields := strings.Fields(strings.SplitN(line, "#", 2)[0])
		if len(fields) > 0 && fields[0] == "nameserver" {
			if len(fields) != 2 || fields[1] != "127.0.0.53" {
				return false
			}
			count++
		}
	}
	return count == 1
}

func (p *Platform) validateTunAndInfo(t core.Tun, info core.TunnelInfo) (string, uint32, error) {
	name, err := t.Name()
	if err != nil {
		return "", 0, err
	}
	if !validInterfaceName(name) {
		return "", 0, errors.New("Linux: invalid TUN name")
	}
	p.protector.mu.RLock()
	mark := p.protector.mark
	p.protector.mu.RUnlock()
	if mark == 0 {
		return "", 0, errors.New("Linux: socket protection was not initialized")
	}
	if v := net.ParseIP(info.IP); v == nil || v.To4() == nil || info.PrefixLen < 0 || info.PrefixLen > 32 || info.MTU < 576 || info.MTU > 65535 {
		return "", 0, errors.New("Linux: invalid tunnel settings")
	}
	return name, mark, nil
}

func (p *Platform) installFirewallTable(ctx context.Context, st *core.State, commit func() error, tunName string, mark uint32, fullTunnel bool) error {
	// A unique table avoids modifying any existing firewall rules. Journal the
	// intent first so cleanup after a crash knows which table to remove.
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	st.IPv6Service = "meridian_" + hex.EncodeToString(random[:])
	st.IPv6Off = true
	if err := commit(); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "add table inet %s\n", st.IPv6Service)
	if fullTunnel {
		fmt.Fprintf(&b, "add set inet %s direct_v4 { type ipv4_addr; flags interval; auto-merge; }\n", st.IPv6Service)
		var seed []string
		for _, raw := range st.ExceptionTargets {
			if pfx, ok := parseRouteTarget(raw); ok {
				seed = append(seed, pfx.String())
			}
		}
		if len(seed) > 0 {
			fmt.Fprintf(&b, "add element inet %s direct_v4 { %s }\n", st.IPv6Service, strings.Join(seed, ", "))
		}
	}
	fmt.Fprintf(&b, "add chain inet %s output { type filter hook output priority -150; policy accept; }\n", st.IPv6Service)
	fmt.Fprintf(&b, "add rule inet %s output oifname %q counter accept\n", st.IPv6Service, "lo")
	fmt.Fprintf(&b, "add rule inet %s output meta nfproto ipv6 counter drop\n", st.IPv6Service)
	fmt.Fprintf(&b, "add rule inet %s output oifname %q counter accept\n", st.IPv6Service, tunName)
	if fullTunnel {
		fmt.Fprintf(&b, "add rule inet %s output meta mark %d counter accept\n", st.IPv6Service, mark)
		if st.PhysicalInterface != "" && validInterfaceName(st.PhysicalInterface) {
			fmt.Fprintf(&b, "add rule inet %s output oifname %q ip daddr @direct_v4 counter accept\n", st.IPv6Service, st.PhysicalInterface)
		} else {
			fmt.Fprintf(&b, "add rule inet %s output ip daddr @direct_v4 counter accept\n", st.IPv6Service)
		}
		fmt.Fprintf(&b, "add rule inet %s output counter drop\n", st.IPv6Service)
	}
	if _, err := p.run.RunWithInput(ctx, nft, b.String(), "-f", "-"); err != nil {
		return fmt.Errorf("Linux: VPN firewall: %w", err)
	}
	return nil
}

func (p *Platform) configureTunAddress(ctx context.Context, name string, info core.TunnelInfo) error {
	for _, args := range [][]string{
		{"link", "set", "dev", name, "mtu", strconv.Itoa(int(info.MTU)), "up"},
		{"address", "add", fmt.Sprintf("%s/%d", info.IP, info.PrefixLen), "dev", name},
	} {
		if _, err := p.run.Run(ctx, ip, args...); err != nil {
			return err
		}
	}
	return nil
}

func (p *Platform) configureTunnelDNS(ctx context.Context, st *core.State, name string, commit func() error) error {
	st.TunnelDNSSet = true
	if err := commit(); err != nil {
		return err
	}
	dnsArgs := append([]string{"dns", name}, tunnelDNS...)
	if _, err := p.run.Run(ctx, resolvectl, dnsArgs...); err != nil {
		return err
	}
	if _, err := p.run.Run(ctx, resolvectl, "domain", name, "~."); err != nil {
		return err
	}
	// Best-effort: prevent opportunistic DoT or missed default-route preference on split tunnels.
	_, _ = p.run.Run(ctx, resolvectl, "dnsovertls", name, "no")
	_, _ = p.run.Run(ctx, resolvectl, "default-route", name, "yes")
	_, _ = p.run.Run(ctx, resolvectl, "flush-caches")
	return nil
}

func (p *Platform) Apply(ctx context.Context, st *core.State, t core.Tun, info core.TunnelInfo, commit func() error) error {
	name, mark, err := p.validateTunAndInfo(t, info)
	if err != nil {
		return err
	}
	p.AttachJournal(st, commit)
	p.setActiveTun(t)

	if err := p.installFirewallTable(ctx, st, commit, name, mark, true); err != nil {
		return err
	}
	st.UtunName = name
	if err = commit(); err != nil {
		return err
	}
	if err := p.configureTunAddress(ctx, name, info); err != nil {
		return err
	}
	st.FullTunnelSet = true
	if err = commit(); err != nil {
		return err
	}
	for _, prefix := range []string{"0.0.0.0/1", "128.0.0.0/1"} {
		if _, err = p.run.Run(ctx, ip, "route", "add", prefix, "dev", name); err != nil {
			return err
		}
	}
	return p.configureTunnelDNS(ctx, st, name, commit)
}

func (p *Platform) Restore(ctx context.Context, st *core.State) error {
	p.activeTunMu.Lock()
	tf := p.activeTun
	p.activeTun = nil
	p.activeTunMu.Unlock()
	if tf != nil {
		tf.SetInboundHook(nil)
	}
	p.tunnelOnlyMu.Lock()
	p.tunnelOnly = nil
	p.tunnelOnlyMu.Unlock()
	p.directMu.Lock()
	p.direct = nil
	p.directHave = map[netip.Prefix]bool{}
	p.journalSt = nil
	p.journalCommit = nil
	p.directMu.Unlock()

	var failures []error
	// Read the interface inventory rather than treating every lookup error as
	// absence: failing closed preserves the journal for retry.
	out, err := p.run.Run(ctx, ip, "-j", "link", "show")
	present := false
	if err != nil {
		failures = append(failures, err)
	} else {
		var links []struct {
			Name string `json:"ifname"`
		}
		if err := json.Unmarshal([]byte(out), &links); err != nil {
			failures = append(failures, err)
		} else {
			for _, link := range links {
				if link.Name == st.UtunName && st.UtunName != "" {
					present = true
				}
			}
			// The session closes its non-persistent TUN before Restore. If a
			// device with this name still exists, identity is unproven: it may
			// have been replaced by another process after a crash. Never reset
			// DNS or routes on that device by name alone.
			if present && (st.TunnelDNSSet || st.FullTunnelSet) {
				failures = append(failures, errors.New("Linux: tunnel name exists after close; refusing to alter an unverified interface"))
			}
		}
	}
	// Keep the fail-closed firewall when interface ownership or inventory is
	// uncertain. The caller retains the journal and can retry or inspect.
	if len(failures) != 0 {
		return errors.Join(failures...)
	}

	if len(st.ExceptionTargets) > 0 {
		if err := p.removeRoutes(ctx, st.ExceptionTargets); err != nil {
			failures = append(failures, err)
		}
	}
	if len(st.RUDirectRoutes) > 0 {
		if err := p.removeRoutes(ctx, st.RUDirectRoutes); err != nil {
			failures = append(failures, err)
		}
	}

	if st.IPv6Off {
		name := st.IPv6Service
		if !validFirewallName(name) {
			failures = append(failures, errors.New("Linux: invalid firewall journal"))
		} else {
			// List first so cleanup is idempotent when the table was not created.
			out, err := p.run.Run(ctx, nft, "-j", "list", "tables")
			if err != nil {
				failures = append(failures, err)
			} else {
				var listing struct {
					Nftables []struct {
						Table *struct {
							Family string `json:"family"`
							Name   string `json:"name"`
						} `json:"table"`
					} `json:"nftables"`
				}
				if err := json.Unmarshal([]byte(out), &listing); err != nil {
					failures = append(failures, err)
				} else {
					for _, item := range listing.Nftables {
						if item.Table != nil && item.Table.Family == "inet" && item.Table.Name == name {
							if _, err := p.run.Run(ctx, nft, "delete", "table", "inet", name); err != nil {
								failures = append(failures, err)
							}
							break
						}
					}
				}
			}
		}
	}
	return errors.Join(failures...)
}

func (p *Platform) removeRoutes(ctx context.Context, targets []string) error {
	var failures []error
	for _, raw := range targets {
		pfx, ok := parseRouteTarget(raw)
		if !ok {
			continue
		}
		target := pfx.String()
		out, err := p.run.Run(ctx, ip, "-j", "route", "show", "exact", target)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		trimmed := strings.TrimSpace(out)
		if trimmed == "" || trimmed == "[]" {
			continue
		}
		if _, err := p.run.Run(ctx, ip, "route", "del", target); err != nil {
			if !strings.Contains(err.Error(), "No such process") {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func parseRouteTarget(s string) (netip.Prefix, bool) {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		p = p.Masked()
		if !p.Addr().Is4() || p.Bits() < 1 {
			return netip.Prefix{}, false
		}
		return p, true
	}
	if a, err := netip.ParseAddr(s); err == nil {
		a = a.Unmap()
		if !a.Is4() {
			return netip.Prefix{}, false
		}
		return netip.PrefixFrom(a, 32), true
	}
	return netip.Prefix{}, false
}

func validInterfaceName(name string) bool {
	if len(name) == 0 || len(name) > 15 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return name != "." && name != ".."
}

func validFirewallName(name string) bool {
	if !strings.HasPrefix(name, "meridian_") || len(name) != len("meridian_")+24 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(name, "meridian_"))
	return err == nil
}

func (p *Platform) ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, e := os.FindProcess(pid)
	if e != nil {
		return false
	}
	e = proc.Signal(syscall.Signal(0))
	return e == nil || errors.Is(e, syscall.EPERM)
}

func concurrentResolveNames(
	ctx context.Context,
	names []string,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
	onUnresolved func(),
	onStub func(),
	onAddr func(netip.Addr),
) error {
	if len(names) == 0 || lookup == nil {
		return ctx.Err()
	}
	work := make(chan string, len(names))
	for _, n := range names {
		work <- n
	}
	close(work)
	workers := lookupWorkers
	if len(names) < workers {
		workers = len(names)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range work {
				if ctx.Err() != nil {
					return
				}
				lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
				addrs, err := lookup(lctx, "ip4", name)
				cancel()
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					if onUnresolved != nil {
						onUnresolved()
					}
					continue
				}
				usable := false
				sawStub := false
				for _, a := range addrs {
					a = a.Unmap()
					if !core.TunnelOnlyRoutable(a) {
						sawStub = true
						continue
					}
					usable = true
					if onAddr != nil {
						onAddr(a)
					}
				}
				if sawStub && !usable && onStub != nil {
					onStub()
				}
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

var _ core.Platform = (*Platform)(nil)
