package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
)

// ErrBlockedAddress is returned by Dialer for an address a sandbox must not
// reach.
var ErrBlockedAddress = errors.New("blocked address")

// Dialer opens the connections the worker makes for a sandbox. It resolves a
// name, checks every resolved address and dials only an allowed one, on the
// address it checked, so a name cannot change its answer between check and
// dial. IPv4-mapped IPv6 addresses are unmapped first; loopback and
// unspecified addresses are always refused, also when Blocked is empty.
type Dialer struct {
	// Blocked are the CIDRs (sandbox.blocked_cidrs) that are refused.
	Blocked []netip.Prefix
	// Resolver looks a name up; nil: net.DefaultResolver.
	Resolver interface {
		LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
	}
	// Dial opens a connection; nil: a net.Dialer.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// Check returns an error wrapping ErrBlockedAddress when addr is refused.
func (d Dialer) Check(addr netip.Addr) error {
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsUnspecified() {
		return fmt.Errorf("%w: %s is a loopback or unspecified address", ErrBlockedAddress, addr)
	}
	for _, p := range d.Blocked {
		if p.Contains(addr) {
			return fmt.Errorf("%w: %s is in sandbox.blocked_cidrs entry %s", ErrBlockedAddress, addr, p)
		}
	}
	return nil
}

// DialContext resolves address (host:port), refuses it when any resolved
// address is blocked and dials the first address that connects.
func (d Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", address, err)
	}
	var addrs []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		addrs = []netip.Addr{ip}
	} else {
		var r interface {
			LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
		} = net.DefaultResolver
		if d.Resolver != nil {
			r = d.Resolver
		}
		if addrs, err = r.LookupNetIP(ctx, "ip", host); err != nil {
			return nil, fmt.Errorf("dial %s: %w", address, err)
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("dial %s: no address", address)
	}
	for i, a := range addrs {
		addrs[i] = a.Unmap().WithZone("")
		if err := d.Check(addrs[i]); err != nil {
			return nil, fmt.Errorf("dial %s: %w", address, err)
		}
	}
	dial := d.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	var last error
	for _, a := range addrs {
		c, err := dial(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, fmt.Errorf("dial %s: %w", address, last)
}
