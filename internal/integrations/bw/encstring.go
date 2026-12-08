package bw

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

// Errors of the protocol, distinct so callers and tests can tell them apart.
var (
	ErrMalformedToken      = errors.New("malformed access token")
	ErrMalformedEncString  = errors.New("malformed encstring")
	ErrUnsupportedEncType  = errors.New("unsupported encstring type")
	ErrWrongMAC            = errors.New("wrong MAC")
	ErrInvalidPadding      = errors.New("invalid padding")
	ErrLoginIncomplete     = errors.New("login response incomplete")
	ErrLoginPayloadInvalid = errors.New("login payload invalid")
	ErrUnauthorized        = errors.New("unauthorized")
	ErrAccessDenied        = errors.New("access denied")
	ErrSecretNotFound      = errors.New("secret not found")
	ErrSecretIncomplete    = errors.New("secret response incomplete")
	ErrSecretNotText       = errors.New("secret value is not text")
)

// hkdfExpand is HKDF-Expand (RFC 5869) with SHA-256.
func hkdfExpand(prk, info []byte, n int) []byte {
	var out, t []byte
	for i := byte(1); len(out) < n; i++ {
		m := hmac.New(sha256.New, prk)
		m.Write(t)
		m.Write(info)
		m.Write([]byte{i})
		t = m.Sum(nil)
		out = append(out, t...)
	}
	return out[:n]
}

// deriveTokenKey expands the 16-byte seed of an access token into the
// encryption and MAC keys of the token key: one 64-byte expand, first half
// encrypts, second half authenticates.
func deriveTokenKey(seed []byte) (enc, mac []byte) {
	m := hmac.New(sha256.New, []byte("bitwarden-accesstoken"))
	m.Write(seed)
	okm := hkdfExpand(m.Sum(nil), []byte("sm-access-token"), 64)
	return okm[:32], okm[32:]
}

// decryptEncString decrypts an EncString of type 2, checking the MAC first.
func decryptEncString(s string, enc, mac []byte) ([]byte, error) {
	typ, rest, ok := strings.Cut(s, ".")
	if !ok {
		return nil, ErrMalformedEncString
	}
	if typ != "2" {
		return nil, ErrUnsupportedEncType
	}
	parts := strings.Split(rest, "|")
	if len(parts) != 3 {
		return nil, ErrMalformedEncString
	}
	var f [3][]byte
	for i, p := range parts {
		b, err := base64.StdEncoding.DecodeString(p)
		if err != nil {
			return nil, ErrMalformedEncString
		}
		f[i] = b
	}
	iv, data, sum := f[0], f[1], f[2]
	if len(iv) != 16 || len(sum) != 32 || len(data) == 0 || len(data)%16 != 0 {
		return nil, ErrMalformedEncString
	}
	m := hmac.New(sha256.New, mac)
	m.Write(iv)
	m.Write(data)
	if !hmac.Equal(m.Sum(nil), sum) {
		return nil, ErrWrongMAC
	}
	block, err := aes.NewCipher(enc)
	if err != nil {
		return nil, ErrMalformedEncString
	}
	pt := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, data)
	n := int(pt[len(pt)-1])
	if n < 1 || n > 16 || n > len(pt) {
		return nil, ErrInvalidPadding
	}
	for _, b := range pt[len(pt)-n:] {
		if int(b) != n {
			return nil, ErrInvalidPadding
		}
	}
	return pt[:len(pt)-n], nil
}
