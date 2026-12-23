//go:build linux

package linux

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"

	"github.com/JinComputers/meridian-desktop/core"
)

var _ core.TunnelRouter = (*Platform)(nil)

type tunnelOnlyState struct {
	p       *Platform
	utun    string
	matcher *core.DomainMatcher
	dns     map[netip.Addr]bool

	mu   sync.Mutex
	have map[netip.Prefix]bool
}

func (p *Platform) getTunnelOnly() *tunnelOnlyState {
	p.tunnelOnlyMu.Lock()
	to := p.tunnelOnly
	p.tunnelOnlyMu.Unlock()
	return to
}

// ApplyTunnelOnly configures black-mode split tunneling: only tunnel DNS and
// entries from the list (domains/subdomains, IPv4 addresses, CIDRs) are routed
// through the TUN; all other IPv4 traffic goes directly via the physical
// interface while IPv6 stays blocked to prevent leaks.
func (p *Platform) ApplyTunnelOnly(ctx context.Context, st *core.State, t core.Tun, info core.TunnelInfo, entries []string, commit func() error) error {
	name, mark, err := p.validateTunAndInfo(t, info)
	if err != nil {
		return err
	}
	p.AttachJournal(st, commit)
	p.setActiveTun(t)

	if err := p.installFirewallTable(ctx, st, commit, name, mark, false); err != nil {
		return err
	}
	st.UtunName = name
	if err := commit(); err != nil {
		return err
	}
	if err := p.configureTunAddress(ctx, name, info); err != nil {
		return err
	}
	for _, s := range tunnelDNS {
		a, err := netip.ParseAddr(s)
		if err != nil {
			continue
		}
		pfx := netip.PrefixFrom(a, 32)
		if _, err := p.run.Run(ctx, ip, "route", "replace", pfx.String(), "dev", name); err != nil {
			return fmt.Errorf("ApplyTunnelOnly: DNS route: %w", err)
		}
	}
	if err := p.configureTunnelDNS(ctx, st, name, commit); err != nil {
		return err
	}

	have := make(map[netip.Prefix]bool, len(tunnelDNS))
	for a := range tunnelDNSAddrs {
		have[netip.PrefixFrom(a, 32)] = true
	}
	to := &tunnelOnlyState{
		p:       p,
		utun:    name,
		matcher: core.NewDomainMatcher(entries),
		dns:     tunnelDNSAddrs,
		have:    have,
	}
	p.tunnelOnlyMu.Lock()
	p.tunnelOnly = to
	p.tunnelOnlyMu.Unlock()

	if tf, ok := t.(*TunFlow); ok && !to.matcher.Empty() {
		tf.SetInboundHook(to.inspect)
	}
	if len(entries) == 0 {
		p.log("чёрный режим: список пуст — в туннель не идёт ничего (кроме DNS)")
		return nil
	}
	added, err := to.applyEntries(ctx, entries)
	if err != nil {
		return err
	}
	if added == 0 {
		return errors.New("чёрный режим: не удалось проложить ни одного маршрута по списку")
	}
	p.log("чёрный режим поднят на %s: маршрутов %d", name, added)
	return nil
}

// RefreshTunnelOnly re-resolves domain entries and appends new TUN routes.
func (p *Platform) RefreshTunnelOnly(ctx context.Context, entries []string) error {
	to := p.getTunnelOnly()
	if to == nil || len(entries) == 0 {
		return nil
	}
	_, err := to.applyEntries(ctx, entries)
	return err
}

func (to *tunnelOnlyState) inspect(pkt []byte) {
	for _, a := range core.TunnelDNSAnswer(pkt, to.dns, to.matcher) {
		a = a.Unmap()
		if !core.TunnelOnlyRoutable(a) {
			to.p.log("чёрный режим: адрес-заглушка в DNS-ответе пропущен")
			continue
		}
		if isTunnelDNS(a) {
			continue
		}
		_, _ = to.addRoute(context.Background(), netip.PrefixFrom(a, 32))
	}
}

func (to *tunnelOnlyState) applyEntries(ctx context.Context, entries []string) (int, error) {
	var prefixes []netip.Prefix
	var names []string
	var stubLogged, unresolvedLogged bool

	for _, e := range entries {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if pfx, ok := parseRouteTarget(e); ok {
			if !core.TunnelOnlyRoutable(pfx.Addr()) {
				if !stubLogged {
					to.p.log("чёрный режим: адрес-заглушка в списке пропущен")
					stubLogged = true
				}
				continue
			}
			prefixes = append(prefixes, pfx)
			continue
		}
		// Reject invalid IPv6 literals or unparseable non-domain entries safely.
		if addr, err := netip.ParseAddr(e); err == nil {
			if !addr.Is4() || !core.TunnelOnlyRoutable(addr) {
				if !stubLogged {
					to.p.log("чёрный режим: адрес-заглушка в списке пропущен")
					stubLogged = true
				}
			}
			continue
		}
		names = append(names, e)
	}

	added := 0
	var addedMu sync.Mutex
	recordRoute := func(pfx netip.Prefix) {
		present, err := to.addRoute(ctx, pfx)
		if err != nil {
			return
		}
		if present {
			addedMu.Lock()
			added++
			addedMu.Unlock()
		}
	}

	for _, pfx := range prefixes {
		recordRoute(pfx)
	}

	err := concurrentResolveNames(
		ctx,
		names,
		to.p.lookupIP,
		func() {
			addedMu.Lock()
			if !unresolvedLogged {
				to.p.log("чёрный режим: домен списка не резолвится — пропущен")
				unresolvedLogged = true
			}
			addedMu.Unlock()
		},
		func() {
			addedMu.Lock()
			if !stubLogged {
				to.p.log("чёрный режим: полученный адрес-заглушка пропущен")
				stubLogged = true
			}
			addedMu.Unlock()
		},
		func(a netip.Addr) {
			recordRoute(netip.PrefixFrom(a, 32))
		},
	)
	return added, err
}

func (to *tunnelOnlyState) addRoute(ctx context.Context, pfx netip.Prefix) (bool, error) {
	pfx = pfx.Masked()
	if !pfx.IsValid() || pfx.Bits() < 1 || !core.TunnelOnlyRoutable(pfx.Addr()) || isTunnelDNS(pfx.Addr()) {
		return false, nil
	}
	if to.p.isDirectTarget(pfx) {
		return false, nil
	}
	to.mu.Lock()
	if to.have[pfx] {
		to.mu.Unlock()
		return true, nil
	}
	to.mu.Unlock()

	if _, err := to.p.run.Run(ctx, ip, "route", "replace", pfx.String(), "dev", to.utun); err != nil {
		return false, err
	}
	to.mu.Lock()
	to.have[pfx] = true
	to.mu.Unlock()
	return true, nil
}
