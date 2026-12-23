//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"

	"github.com/JinComputers/meridian-desktop/core"
	"github.com/JinComputers/meridian-desktop/core/rudirect"
)

var (
	_ core.DirectRouter   = (*Platform)(nil)
	_ core.RUDirectRouter = (*Platform)(nil)
)

var ruDomain = func() map[string]bool {
	m := make(map[string]bool, len(rudirect.Domains))
	for _, d := range rudirect.Domains {
		m[d] = true
	}
	return m
}()

type directState struct {
	matcher     *core.DomainMatcher
	hasDNSProxy bool
}

// ApplyDirect configures white-mode direct bypasses for domains, IPv4 addresses,
// and CIDRs: matching traffic is routed via the physical gateway and allowed in
// nftables direct_v4. When a TunFlow is active, DNS answers for matching domains
// (including rudirect.Domains minus rudirect.Exclusions) install bypass routes
// before packets are delivered to the kernel.
func (p *Platform) ApplyDirect(ctx context.Context, st *core.State, domains []string, commit func() error) error {
	p.AttachJournal(st, commit)
	names, prefixes, sawStub := splitDirect(domains)
	if sawStub {
		p.log("прямые домены: адрес-заглушка в списке пропущен")
	}

	matcher := core.NewDirectMatcher(names)
	tf := p.getActiveTun()
	hasHook := tf != nil && !matcher.Empty()

	p.directMu.Lock()
	p.direct = &directState{matcher: matcher, hasDNSProxy: hasHook}
	p.directMu.Unlock()

	if hasHook {
		tf.SetInboundHook(func(pkt []byte) {
			for _, a := range core.TunnelDNSAnswer(pkt, tunnelDNSAddrs, matcher) {
				a = a.Unmap()
				if !core.TunnelOnlyRoutable(a) {
					p.log("прямые домены: адрес-заглушка в DNS-ответе пропущен")
					continue
				}
				if isTunnelDNS(a) {
					continue
				}
				_ = p.addDirectRoute(context.Background(), netip.PrefixFrom(a, 32))
			}
		})
	}

	if len(names) > 0 {
		st.DirectDNSSet = true
		if err := commit(); err != nil {
			return fmt.Errorf("ApplyDirect: журнал: %w", err)
		}
	}

	added, hasRU, err := p.applyDirectEntries(ctx, names, prefixes, hasHook)
	if err != nil {
		return err
	}
	if len(domains) > 0 && !hasRU && added == 0 {
		return errors.New("прямые домены: не удалось проложить ни одного маршрута по списку")
	}
	return nil
}

// RefreshDirect resolves manual direct domains and adds new bypass routes.
func (p *Platform) RefreshDirect(ctx context.Context, domains []string) error {
	names, prefixes, _ := splitDirect(domains)
	p.directMu.Lock()
	hasHook := p.direct != nil && p.direct.hasDNSProxy
	p.directMu.Unlock()
	_, _, err := p.applyDirectEntries(ctx, names, prefixes, hasHook)
	return err
}

// ApplyRUDirect installs static prefix bypasses via the physical gateway.
func (p *Platform) ApplyRUDirect(ctx context.Context, st *core.State, prefixes []netip.Prefix, commit func() error) error {
	if st.PhysicalInterface == "" || !validInterfaceName(st.PhysicalInterface) {
		return errors.New("ApplyRUDirect: отсутствует физический интерфейс")
	}
	var valid []netip.Prefix
	var list []string
	for _, pfx := range prefixes {
		pfx = pfx.Masked()
		if !pfx.IsValid() || !pfx.Addr().Is4() || pfx.Bits() < 1 || !core.TunnelOnlyRoutable(pfx.Addr()) || isTunnelDNS(pfx.Addr()) {
			continue
		}
		valid = append(valid, pfx)
		list = append(list, pfx.String())
	}
	st.RUDirectRoutes = list
	if err := commit(); err != nil {
		st.RUDirectRoutes = nil
		return fmt.Errorf("ApplyRUDirect: журнал: %w", err)
	}
	var errs []error
	for _, pfx := range valid {
		if err := p.installDirectOSRoute(ctx, st, pfx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Platform) applyDirectEntries(ctx context.Context, names []string, prefixes []netip.Prefix, hasHook bool) (int, bool, error) {
	added := 0
	var addedMu sync.Mutex
	record := func(pfx netip.Prefix) {
		if err := p.addDirectRoute(ctx, pfx); err != nil {
			return
		}
		addedMu.Lock()
		added++
		addedMu.Unlock()
	}

	for _, pfx := range prefixes {
		if ctx.Err() != nil {
			return added, false, ctx.Err()
		}
		record(pfx)
	}

	var lookupNames []string
	hasRU := false
	for _, name := range names {
		if ruDomain[name] {
			hasRU = true
			if hasHook {
				continue
			}
		}
		if !strings.Contains(name, ".") {
			continue
		}
		lookupNames = append(lookupNames, name)
	}

	var unresolvedLogged, stubLogged bool
	err := concurrentResolveNames(
		ctx,
		lookupNames,
		p.lookupIP,
		func() {
			addedMu.Lock()
			if !unresolvedLogged {
				p.log("прямые домены: домен списка не резолвится — пропущен")
				unresolvedLogged = true
			}
			addedMu.Unlock()
		},
		func() {
			addedMu.Lock()
			if !stubLogged {
				p.log("прямые домены: полученный адрес-заглушка пропущен")
				stubLogged = true
			}
			addedMu.Unlock()
		},
		func(a netip.Addr) {
			record(netip.PrefixFrom(a, 32))
		},
	)
	return added, hasRU && hasHook, err
}

func (p *Platform) excludeHost(host string) {
	pfx, ok := parseRouteTarget(host)
	if !ok {
		return
	}
	_ = p.addDirectRoute(context.Background(), pfx)
}

func (p *Platform) isDirectTarget(pfx netip.Prefix) bool {
	pfx = pfx.Masked()
	p.directMu.Lock()
	ok := p.directHave[pfx]
	p.directMu.Unlock()
	return ok
}

func (p *Platform) addDirectRoute(ctx context.Context, pfx netip.Prefix) error {
	pfx = pfx.Masked()
	if !pfx.IsValid() || pfx.Bits() < 1 || !core.TunnelOnlyRoutable(pfx.Addr()) || isTunnelDNS(pfx.Addr()) {
		return errors.New("недопустимый прямой адрес")
	}

	p.directMu.Lock()
	defer p.directMu.Unlock()

	if p.directHave[pfx] {
		return nil
	}
	st := p.journalSt
	commit := p.journalCommit
	if st == nil || commit == nil {
		return errors.New("журнал прямых маршрутов не подключён")
	}
	if st.PhysicalInterface == "" || !validInterfaceName(st.PhysicalInterface) {
		return errors.New("отсутствует физический интерфейс")
	}
	target := pfx.String()
	exists := false
	for _, existing := range st.ExceptionTargets {
		if existing == target {
			exists = true
			break
		}
	}
	if !exists {
		st.ExceptionTargets = append(st.ExceptionTargets, target)
		if err := commit(); err != nil {
			st.ExceptionTargets = st.ExceptionTargets[:len(st.ExceptionTargets)-1]
			return err
		}
	}
	if err := p.installDirectOSRoute(ctx, st, pfx); err != nil {
		return err
	}
	p.directHave[pfx] = true
	return nil
}

func (p *Platform) installDirectOSRoute(ctx context.Context, st *core.State, pfx netip.Prefix) error {
	target := pfx.String()
	if st.IPv6Off && st.FullTunnelSet && validFirewallName(st.IPv6Service) {
		elem := fmt.Sprintf("add element inet %s direct_v4 { %s }\n", st.IPv6Service, target)
		if _, err := p.run.RunWithInput(ctx, nft, elem, "-f", "-"); err != nil {
			return err
		}
	}
	args := []string{"route", "replace", target}
	if st.PhysicalGateway != "" {
		if gw, err := netip.ParseAddr(st.PhysicalGateway); err == nil && gw.Is4() {
			args = append(args, "via", gw.String())
		}
	}
	args = append(args, "dev", st.PhysicalInterface)
	if _, err := p.run.Run(ctx, ip, args...); err != nil {
		return err
	}
	return nil
}

func splitDirect(domains []string) (names []string, prefixes []netip.Prefix, sawStub bool) {
	for _, d := range domains {
		if pfx, ok := parseRouteTarget(d); ok {
			if !core.TunnelOnlyRoutable(pfx.Addr()) || isTunnelDNS(pfx.Addr()) {
				sawStub = true
				continue
			}
			prefixes = append(prefixes, pfx)
			continue
		}
		if a, err := netip.ParseAddr(d); err == nil {
			if !a.Is4() || !core.TunnelOnlyRoutable(a) || isTunnelDNS(a) {
				sawStub = true
			}
			continue
		}
		names = append(names, d)
	}
	return names, prefixes, sawStub
}
