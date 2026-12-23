package oci

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"

	"orc/internal/core"
	"orc/internal/cp"
	"orc/internal/plugin"
	"orc/internal/secret"
)

type yamlDec struct{ src string }

func (d yamlDec) Decode(v any) error {
	return yaml.UnmarshalWithOptions([]byte(d.src), v, yaml.Strict())
}

func fakeRegistry(t *testing.T) (reg, realmSrv *httptest.Server, lastAuth *string) {
	t.Helper()
	var auth string
	realmSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		if u != "bob" || p != "pw" || r.URL.Query().Get("service") != "svc" {
			w.WriteHeader(401)
			return
		}
		_, _ = fmt.Fprintf(w, `{"token":"T-%s"}`, r.URL.Query().Get("scope"))
	}))
	t.Cleanup(realmSrv.Close)
	reg = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Www-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="svc"`, realmSrv.URL))
		w.WriteHeader(401)
	}))
	t.Cleanup(reg.Close)
	return reg, realmSrv, &auth
}

func newTestProxy(t *testing.T, regURL string) *registryProxy {
	t.Helper()
	t.Setenv("OCI_TEST_USER", "bob")
	t.Setenv("OCI_TEST_PASS", "pw")
	clock := &fakeClock{t: time.Unix(1000, 0)}
	px, err := newProxy("acr", Registry{URL: regURL, Username: "env:OCI_TEST_USER", Password: "env:OCI_TEST_PASS"},
		secret.NewResolver(clock), newTokens(clock, nil))
	if err != nil {
		t.Fatal(err)
	}
	return px
}

func TestProxyPrepare(t *testing.T) {
	reg, _, _ := fakeRegistry(t)
	px := newTestProxy(t, reg.URL)
	req := httptest.NewRequest("GET", "http://gw/v2/lib/alpine/manifests/latest", nil)
	if err := px.Prepare(context.Background(), "e", core.JobGrant{}, req); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer T-repository:lib/alpine:pull" {
		t.Errorf("Authorization = %q", got)
	}
	if "http://"+req.Host != reg.URL {
		t.Errorf("host = %q, want registry %s", req.Host, reg.URL)
	}
	head := httptest.NewRequest("HEAD", "http://gw/v2/lib/alpine/blobs/sha256:a", nil)
	if err := px.Prepare(context.Background(), "e", core.JobGrant{}, head); err != nil {
		t.Fatal(err)
	}
}

func TestProxyRefusesWrites(t *testing.T) {
	px := newTestProxy(t, "http://127.0.0.1:1")
	for _, m := range []string{"PUT", "POST", "DELETE", "PATCH"} {
		err := px.Prepare(context.Background(), "e", core.JobGrant{}, httptest.NewRequest(m, "http://gw/v2/x/blobs/uploads/", nil))
		if !errors.Is(err, cp.ErrRefused) {
			t.Errorf("%s: err = %v, want refused", m, err)
		}
	}
}

func TestProxyBadCredentialsIsScriptError(t *testing.T) {
	reg, _, _ := fakeRegistry(t)
	px := newTestProxy(t, reg.URL)
	t.Setenv("OCI_TEST_PASS", "wrong")
	err := px.Prepare(context.Background(), "e", core.JobGrant{}, httptest.NewRequest("GET", "http://gw/v2/x/manifests/1", nil))
	if !errors.Is(err, cp.ErrScript) || errors.Is(err, cp.ErrRefused) {
		t.Errorf("err = %v, want script error", err)
	}
}

const cpCfg = "registries:\n  acr:\n    url: https://acme.azurecr.io\n    username: env:U\n    password: env:P\n  hub:\n    url: https://registry-1.docker.io\n    username: env:U\n    password: env:P\n"

func TestPluginWithRegistries(t *testing.T) {
	cfg := yamlDec{cpCfg}
	built, err := Plugin().Build(plugin.PluginDeps{Clock: &fakeClock{}, Secrets: secret.NewResolver(&fakeClock{})}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Proxies) != 2 || built.Proxies["oci/acr"] == nil || built.Proxies["oci/hub"] == nil {
		t.Errorf("proxies = %v", built.Proxies)
	}
	plugin.TestPluginWith(t, Plugin(), cfg, built)
}

func TestCheck(t *testing.T) {
	refs := secret.NewChecker(nil, nil)
	for name, tc := range map[string]struct {
		cfg string
		bad string
	}{
		"ok":          {cpCfg, ""},
		"bad name":    {"registries:\n  Acr:\n    url: https://a.io\n    username: env:U\n    password: env:P\n", "lowercase"},
		"bad url":     {"registries:\n  a:\n    url: nope\n    username: env:U\n    password: env:P\n", "absolute URL"},
		"bare ref":    {"registries:\n  a:\n    url: https://a.io\n    username: u\n    password: env:P\n", "username"},
		"no pass":     {"registries:\n  a:\n    url: https://a.io\n    username: env:U\n", "password is required"},
		"unknown key": {"registries:\n  a:\n    url: https://a.io\n    username: env:U\n    password: env:P\n    port: 1\n", "port"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Plugin().Check(yamlDec{tc.cfg}, refs)
			if tc.bad == "" && err != nil || tc.bad != "" && (err == nil || !strings.Contains(err.Error(), tc.bad)) {
				t.Errorf("err = %v, want %q", err, tc.bad)
			}
		})
	}
}

func TestSandboxProxies(t *testing.T) {
	sp, err := ociPlugin{}.SandboxProxies(yamlDec{"registries:\n  acr:\n    url: https://Acme.azurecr.io\n  hub:\n    url: https://registry-1.docker.io:443/\n"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sp) != 2 || sp[0].Name != "oci/acr" || !sp[0].Daemon || sp[0].Port != 0 || sp[0].NoToken ||
		!reflect.DeepEqual(sp[0].Hosts, []string{"acme.azurecr.io"}) || !reflect.DeepEqual(sp[1].Hosts, []string{"registry-1.docker.io"}) {
		t.Errorf("proxies = %+v", sp)
	}
	if sp[0].Env != nil {
		t.Error("env set")
	}
}

func TestSandboxProxiesBadURL(t *testing.T) {
	for name, url := range map[string]string{
		"http":     "http://a.io",
		"port":     "https://a.io:5000",
		"relative": "a.io",
		"empty":    "",
	} {
		_, err := ociPlugin{}.SandboxProxies(yamlDec{"registries:\n  acr:\n    url: '" + url + "'\n"})
		if err == nil || !strings.Contains(err.Error(), "plugins.oci.registries.acr.url") {
			t.Errorf("%s: err = %v, want one naming acr", name, err)
		}
	}
}

func TestPluginSetup(t *testing.T) {
	cfg := yamlDec{"registries:\n  acr:\n    url: https://acme.azurecr.io\n  hub:\n    url: https://registry-1.docker.io\n"}
	ps, err := ociPlugin{}.PluginSetup(cfg, map[string]map[string]any{"oci/hub": {}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`mkdir -p '/etc/docker/certs.d/registry-1.docker.io' && cp "$ORC_CA_CERT" '/etc/docker/certs.d/registry-1.docker.io/ca.crt'`}
	if !reflect.DeepEqual(ps.Commands, want) {
		t.Errorf("commands = %q", ps.Commands)
	}
	ps, err = ociPlugin{}.PluginSetup(cfg, nil)
	if err != nil || len(ps.Commands) != 0 {
		t.Errorf("none granted: %v, %v", ps, err)
	}
}

func TestCheckAccess(t *testing.T) {
	cfg := yamlDec{cpCfg}
	p := ociPlugin{}
	if err := p.CheckAccess(cfg, "oci/acr", nil); err != nil {
		t.Error(err)
	}
	if err := p.CheckAccess(cfg, "oci/acr", map[string]any{}); err != nil {
		t.Error(err)
	}
	if err := p.CheckAccess(cfg, "oci/acr", map[string]any{"x": 1}); err == nil {
		t.Error("settings accepted")
	}
	if err := p.CheckAccess(cfg, "oci/nope", nil); err == nil {
		t.Error("unknown registry accepted")
	}
}

func TestOfflineProxyNames(t *testing.T) {
	got := Plugin().Offline(yamlDec{cpCfg}).ProxyNames
	if len(got) != 2 || got[0] != "oci/acr" || got[1] != "oci/hub" {
		t.Errorf("names = %v", got)
	}
	if n := Plugin().Offline(nil).ProxyNames; len(n) != 0 {
		t.Errorf("names = %v", n)
	}
}
