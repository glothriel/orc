package worker

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"reflect"
	"testing"
	"time"
)

func handshake(t *testing.T, serverCfg *tls.Config, pool *x509.CertPool, host string) (tls.ConnectionState, error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		_ = tls.Server(c, serverCfg).Handshake()
	}()
	cs, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	_ = cs.SetDeadline(time.Now().Add(5 * time.Second))
	client := tls.Client(cs, &tls.Config{RootCAs: pool, ServerName: host, NextProtos: []string{"h2", "http/1.1"}})
	err = client.Handshake()
	return client.ConnectionState(), err
}

func poolOf(t *testing.T, ca *sandboxCA) *x509.CertPool {
	t.Helper()
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(ca.Certificate()) {
		t.Fatal("bad CA PEM")
	}
	return p
}

func TestSandboxCALeafValidates(t *testing.T) {
	ca, err := newSandboxCA()
	if err != nil {
		t.Fatal(err)
	}
	if !ca.cert.IsCA || ca.cert.MaxPathLen != 0 || !ca.cert.MaxPathLenZero {
		t.Fatal("CA constraints wrong")
	}
	cfg, err := ca.LeafConfig("git.example.com")
	if err != nil {
		t.Fatal(err)
	}
	st, err := handshake(t, cfg, poolOf(t, ca), "git.example.com")
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if st.NegotiatedProtocol != "http/1.1" {
		t.Fatalf("ALPN = %q", st.NegotiatedProtocol)
	}
	if _, err := handshake(t, cfg, poolOf(t, ca), "other.example.com"); err == nil {
		t.Fatal("wrong host validated")
	}
}

func TestSandboxCACachesLeaves(t *testing.T) {
	ca, _ := newSandboxCA()
	a, _ := ca.LeafConfig("a.example.com")
	b, _ := ca.LeafConfig("a.example.com")
	c, _ := ca.LeafConfig("c.example.com")
	if a != b || a == c {
		t.Fatal("leaf cache wrong")
	}
}

func TestSandboxCAsAreIsolated(t *testing.T) {
	one, _ := newSandboxCA()
	two, _ := newSandboxCA()
	if string(one.Certificate()) == string(two.Certificate()) {
		t.Fatal("CAs are equal")
	}
	cfg, _ := one.LeafConfig("git.example.com")
	if _, err := handshake(t, cfg, poolOf(t, two), "git.example.com"); err == nil {
		t.Fatal("another sandbox's CA validated the leaf")
	}
}

func TestSandboxCAKeyNotExposed(t *testing.T) {
	typ := reflect.TypeOf(&sandboxCA{})
	for i := 0; i < typ.NumMethod(); i++ {
		switch typ.Method(i).Name {
		case "Certificate", "LeafConfig":
		default:
			t.Fatalf("unexpected exported method %s", typ.Method(i).Name)
		}
	}
}
