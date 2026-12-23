package worker_test

import (
	"context"
	"net"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"

	"orc/internal/worker"
)

type fakeResolver map[string][]string

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, s := range f[host] {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}

func TestDialer(t *testing.T) {
	var dialed []string
	d := worker.Dialer{
		Blocked: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fc00::/7")},
		Resolver: fakeResolver{
			"pub.example":    {"93.184.216.34"},
			"priv.example":   {"93.184.216.34", "10.1.2.3"},
			"mapped.local":   {"::ffff:10.0.0.1"},
			"loop.example":   {"127.0.0.1"},
			"unspec.example": {"0.0.0.0"},
		},
		Dial: func(_ context.Context, _, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			c, _ := net.Pipe()
			return c, nil
		},
	}
	ctx := context.Background()
	c, err := d.DialContext(ctx, "tcp", "pub.example:443")
	require.NoError(t, err)
	_ = c.Close()
	require.Equal(t, []string{"93.184.216.34:443"}, dialed)

	for _, a := range []string{"priv.example:443", "mapped.local:443", "loop.example:443", "unspec.example:443",
		"127.0.0.1:80", "0.0.0.0:80", "[::]:80", "[::1]:80", "[::ffff:127.0.0.1]:80", "[::ffff:10.0.0.1]:80", "10.9.9.9:80", "[fd00::1]:80"} {
		_, err := d.DialContext(ctx, "tcp", a)
		require.ErrorIs(t, err, worker.ErrBlockedAddress, a)
	}
	require.Len(t, dialed, 1)
}

func TestDialerEmptyListStillRefusesLoopback(t *testing.T) {
	d := worker.Dialer{Dial: func(context.Context, string, string) (net.Conn, error) {
		c, _ := net.Pipe()
		return c, nil
	}}
	for _, a := range []string{"127.0.0.1:1", "0.0.0.0:1", "[::]:1", "[::ffff:127.0.0.1]:1", "[::1]:1"} {
		_, err := d.DialContext(context.Background(), "tcp", a)
		require.ErrorIs(t, err, worker.ErrBlockedAddress, a)
	}
	c, err := d.DialContext(context.Background(), "tcp", "10.0.0.1:1")
	require.NoError(t, err)
	_ = c.Close()
}
