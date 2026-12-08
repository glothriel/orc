package bw

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	vecToken   = "0.11111111-2222-3333-4444-555555555555.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA:AAECAwQFBgcICQoLDA0ODw=="
	vecEnc     = "bc5a04910be8149429d1d1e8ab9626f4daf906b1f308066d37e436184c0ab479"
	vecMAC     = "8a5346c46fa6630120f22f6de55bfb7cb3a8bf9793821fc7a038f93f892aa512"
	vecPayload = "2.ICEiIyQlJicoKSorLC0uLw==|uC/uXNOaj2dUtPNiZqdHqF28iKDx6BiRj7fLvCgfSSIoZvOjXKjuogsReOV9zZWMA0/hcp/ChVQR6uzZDTlc16SrtkL02HSUmLM9/rFKbaBquwCRECpFRgTJnWdZ418GzomtbqqIiIJKF09adEfUfA==|XG5t6mnGLR979v0AnW+Xj61rhl9561omgK4+O84rHo4="
	vecValue   = "2.QEFCQ0RFRkdISUpLTE1OTw==|MlhyzTjlTPf4DR4pBiBjRg==|lBbRdFuwVj7dEi141fKJ0FYBiFck9W+0rn22nMCUdcM="
	vecKey     = "2.UFFSU1RVVldYWVpbXF1eXw==|wZbQInq2Mfx6hexbZTFVVg==|DZ5D8z6z2QEy0AuiZsED/Rg1Jb+tzLZyrRPbcmldedw="
	vec16      = "2.YGFiY2RlZmdoaWprbG1ubw==|hJGgxaVG0Cco+DgbCFigkQT7vFCamSokUXbRfXF3Fz8=|CnyODvBnVcY6zkoEyIXuTce5xIu4n87i0fWEmT/Dsaw="
	vecBadMAC  = "2.QEFCQ0RFRkdISUpLTE1OTw==|MlhyzTjlTPf4DR4pBiBjRg==|lBbRdFuwVj7dEi141fKJ0FYBiFck9W+0rn22nMCUdcI="
)

func orgKey() (enc, mac []byte) {
	k := make([]byte, 64)
	for i := range k {
		k[i] = byte(0x80 + i)
	}
	return k[:32], k[32:]
}

func TestDeriveTokenKey(t *testing.T) {
	_, _, seed, err := parseToken(vecToken)
	if err != nil {
		t.Fatal(err)
	}
	enc, mac := deriveTokenKey(seed)
	if hex.EncodeToString(enc) != vecEnc || hex.EncodeToString(mac) != vecMAC {
		t.Fatalf("keys differ: %x %x", enc, mac)
	}
}

func TestParseToken(t *testing.T) {
	id, secret, _, err := parseToken(vecToken)
	if err != nil || id != "11111111-2222-3333-4444-555555555555" || secret != strings.Repeat("A", 30) {
		t.Fatalf("got %q %q %v", id, secret, err)
	}
	for _, bad := range []string{
		strings.Replace(vecToken, "0.", "1.", 1),
		"0.11111111-2222-3333-4444-555555555555.AAAA:AAECAwQFBgcICQoLDA0O",
		"0.11111111-2222-3333-4444-555555555555.AAAA",
		"0.not-a-uuid.AAAA:AAECAwQFBgcICQoLDA0ODw==",
		"", "0.", "0.11111111-2222-3333-4444-555555555555.:AAECAwQFBgcICQoLDA0ODw==",
	} {
		if _, _, _, err := parseToken(bad); !errors.Is(err, ErrMalformedToken) {
			t.Errorf("%q: got %v", bad, err)
		}
	}
	_, err = New("0.x.SECRETVALUE", "", "")
	if err == nil || strings.Contains(err.Error(), "SECRETVALUE") {
		t.Fatalf("err %v", err)
	}
}

func TestDecryptVectors(t *testing.T) {
	te, tm := mustHex(vecEnc), mustHex(vecMAC)
	pt, err := decryptEncString(vecPayload, te, tm)
	if err != nil || len(pt) != 108 {
		t.Fatalf("payload: %d %v", len(pt), err)
	}
	oe, om := orgKey()
	for s, want := range map[string]string{vecValue: "s3cr3t-value", vecKey: "DB_PASSWORD", vec16: "0123456789abcdef"} {
		got, err := decryptEncString(s, oe, om)
		if err != nil || string(got) != want {
			t.Errorf("%s: %q %v", s, got, err)
		}
	}
	if _, err := decryptEncString(vecBadMAC, oe, om); !errors.Is(err, ErrWrongMAC) {
		t.Errorf("bad mac: %v", err)
	}
	for s, want := range map[string]error{
		"3.a|b|c":                        ErrUnsupportedEncType,
		"nodot":                          ErrMalformedEncString,
		"2.a|b":                          ErrMalformedEncString,
		"2.!!|!!|!!":                     ErrMalformedEncString,
		"2.QEFCQ0RFRkdISUpLTE1OTw==||AA": ErrMalformedEncString,
	} {
		if _, err := decryptEncString(s, oe, om); !errors.Is(err, want) {
			t.Errorf("%s: %v want %v", s, err, want)
		}
	}
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

type fake struct {
	logins, gets atomic.Int32
	expiresIn    int
	loginStatus  int
	secretStatus func(n int32, auth string) int
	value        string
	srv          *httptest.Server
}

func newFake(t *testing.T) (*fake, *Client) {
	f := &fake{expiresIn: 3600, loginStatus: 200, value: vecValue}
	mux := http.NewServeMux()
	mux.HandleFunc("/identity/connect/token", func(w http.ResponseWriter, r *http.Request) {
		n := f.logins.Add(1)
		_ = r.ParseForm()
		if r.Method != "POST" || r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("scope") != "api.secrets" ||
			r.Form.Get("client_id") != "11111111-2222-3333-4444-555555555555" || r.Form.Get("client_secret") != strings.Repeat("A", 30) {
			w.WriteHeader(400)
			return
		}
		if f.loginStatus != 200 {
			w.WriteHeader(f.loginStatus)
			_, _ = w.Write([]byte(vecToken))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok` + string(rune('0'+n)) + `","expires_in":` + itoa(f.expiresIn) + `,"encrypted_payload":"` + vecPayload + `"}`))
	})
	mux.HandleFunc("/secrets/", func(w http.ResponseWriter, r *http.Request) {
		n := f.gets.Add(1)
		auth := r.Header.Get("Authorization")
		if f.secretStatus != nil {
			if s := f.secretStatus(n, auth); s != 200 {
				w.WriteHeader(s)
				return
			}
		}
		_, _ = w.Write([]byte(`{"id":"x","value":"` + f.value + `"}`))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	c, err := New(vecToken, f.srv.URL, f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestGetReusesToken(t *testing.T) {
	f, c := newFake(t)
	for i := 0; i < 3; i++ {
		v, err := c.Get(context.Background(), "abc")
		if err != nil || v != "s3cr3t-value" {
			t.Fatalf("%q %v", v, err)
		}
	}
	if f.logins.Load() != 1 {
		t.Fatalf("logins %d", f.logins.Load())
	}
}

func TestGetReloginOnExpiry(t *testing.T) {
	f, c := newFake(t)
	now := time.Now()
	c.now = func() time.Time { return now }
	if _, err := c.Get(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3600*time.Second - 61*time.Second)
	if _, err := c.Get(context.Background(), "a"); err != nil || f.logins.Load() != 1 {
		t.Fatalf("%v %d", err, f.logins.Load())
	}
	now = now.Add(2 * time.Second) // inside the 60 s margin
	if _, err := c.Get(context.Background(), "a"); err != nil || f.logins.Load() != 2 {
		t.Fatalf("%v %d", err, f.logins.Load())
	}
}

func TestGetReloginOn401(t *testing.T) {
	f, c := newFake(t)
	f.secretStatus = func(n int32, auth string) int {
		if auth == "Bearer tok1" {
			return 401
		}
		return 200
	}
	v, err := c.Get(context.Background(), "a")
	if err != nil || v != "s3cr3t-value" || f.logins.Load() != 2 || f.gets.Load() != 2 {
		t.Fatalf("%q %v logins=%d gets=%d", v, err, f.logins.Load(), f.gets.Load())
	}
}

func TestGetSecond401(t *testing.T) {
	f, c := newFake(t)
	f.secretStatus = func(int32, string) int { return 401 }
	if _, err := c.Get(context.Background(), "a"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if f.logins.Load() != 2 || f.gets.Load() != 2 {
		t.Fatalf("logins=%d gets=%d", f.logins.Load(), f.gets.Load())
	}
}

func TestGetErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		value  string
		login  int
		want   string
		is     error
	}{
		{name: "forbidden", status: 403, is: ErrAccessDenied},
		{name: "not found", status: 404, is: ErrSecretNotFound},
		{name: "other", status: 500, want: "secret request failed: status 500"},
		{name: "wrong mac", value: vecBadMAC, is: ErrWrongMAC},
		{name: "empty value", value: "", is: ErrSecretIncomplete},
		{name: "login 503", login: 503, want: "login failed: status 503"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFake(t)
			f.value = tc.value
			if tc.name != "empty value" && tc.value == "" {
				f.value = vecValue
			}
			if tc.login != 0 {
				f.loginStatus = tc.login
			}
			if tc.status != 0 {
				f.secretStatus = func(int32, string) int { return tc.status }
			}
			_, err := c.Get(context.Background(), "a")
			if err == nil {
				t.Fatal("no error")
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("got %v", err)
			}
			if tc.want != "" && err.Error() != tc.want {
				t.Fatalf("got %v", err)
			}
			for _, leak := range []string{vecToken, "AAAAAAAAAA", "s3cr3t-value", "tok1"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaks %q: %v", leak, err)
				}
			}
		})
	}
}

func TestLoginIncomplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"t","expires_in":0,"encrypted_payload":"x"}`))
	}))
	defer srv.Close()
	c, _ := New(vecToken, srv.URL, srv.URL)
	if _, err := c.Get(context.Background(), "a"); !errors.Is(err, ErrLoginIncomplete) {
		t.Fatal(err)
	}
}

func TestConcurrentShareLogin(t *testing.T) {
	f, c := newFake(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Get(context.Background(), "a"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if f.logins.Load() != 1 {
		t.Fatalf("logins %d", f.logins.Load())
	}
}
