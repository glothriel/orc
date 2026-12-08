# Bitwarden Secrets Manager protocol

This document specifies the part of the Bitwarden Secrets Manager protocol that orc's `bw` plugin needs: logging in with a machine account access token and reading one secret by id. It is written from the author's understanding of the protocol, in the author's words, and contains no Bitwarden code, text or test vectors. The vectors below were generated for this document with the script at the end. The author learned the protocol from Bitwarden's public documentation and public sources; they are named only as the place of learning and are not needed to implement the client.

The document suffices to implement a client without Bitwarden sources. It has not been checked against a live account; a deviation found against a real server is fixed here first.

Terms: "base64" is standard base64 with padding (RFC 4648 section 4), unless stated. All hash functions are SHA-256. `||` is byte concatenation.

## 1. Access token

The access token is one string, written `0.<id>.<secret>:<key>`:

| Part | Meaning |
| --- | --- |
| `0` | format version. Any other value is a malformed token |
| `<id>` | UUID of the access token; it is the `client_id` of the login |
| `<secret>` | the client secret, an opaque ASCII string sent as is in the login; it is not base64-decoded |
| `<key>` | base64 of exactly 16 bytes: the seed of the token's encryption key |

Parsing: split the string at `.` into exactly three parts (`0`, `<id>`, and the rest). Split the rest at the **first** `:` into `<secret>` and `<key>`. The secret may not contain `:` or `.`. Reject the token (error `malformed access token`) when the version is not `0`, a part is missing or empty, the id is not a UUID, the key is not valid base64 or does not decode to exactly 16 bytes. An error never contains the token or any part of it.

## 2. Key derivation

The 16-byte seed is expanded into a 64-byte key, split into an encryption half and a MAC half, in two steps:

1. Extract: `prk = HMAC-SHA256(key = "bitwarden-accesstoken", data = seed)`. The salt `bitwarden-accesstoken` (21 ASCII bytes) is the HMAC key and the seed is the message; this is HKDF-Extract (RFC 5869) with that salt and the seed as input keying material. `prk` is 32 bytes.
2. Expand: one HKDF-Expand (RFC 5869) with SHA-256 over `prk`, with `info = "sm-access-token"` (the 15 ASCII bytes) and `L = 64`:
   - `okm = HKDF-Expand(prk, info = "sm-access-token", L = 64)`
   - `enc = okm[0:32]`, the first 32 bytes
   - `mac = okm[32:64]`, the last 32 bytes

   `info` has no counter or length prefix of its own. As L is 64, there are two blocks: `T1 = HMAC-SHA256(prk, info || 0x01)` and `T2 = HMAC-SHA256(prk, T1 || info || 0x02)`; `okm = T1 || T2`.

`enc` is the AES-256 key and `mac` the HMAC key of the *token key*. They decrypt only the login's encrypted payload (section 4). There is no byte-order question: both values are plain byte strings.

## 3. EncString type 2

An EncString is the text form of an encrypted value, `2.<iv>|<data>|<mac>`:

- `2` is the type: AES-256-CBC with HMAC-SHA256. A different type is the error `unsupported encstring type`.
- After the `.`, exactly three fields separated by `|`, each base64. Any other count, a field that is not valid base64, an `iv` that is not 16 bytes, a `mac` that is not 32 bytes or an empty `data`, or a `data` whose length is not a multiple of 16, is the error `malformed encstring`.
- `iv` is the CBC initialisation vector; `data` is the ciphertext.

Decrypting with the keys `enc` (32 bytes) and `mac` (32 bytes):

1. Compute `HMAC-SHA256(mac, iv || data)`: the IV first, then the ciphertext, both raw bytes, with nothing else (no type byte, no lengths).
2. Compare it with the `mac` field in constant time. When they differ, the error is `wrong MAC`, and nothing is decrypted: **the MAC is checked before decryption**.
3. Decrypt `data` with AES-256-CBC, key `enc`, IV `iv`.
4. Remove PKCS#7 padding (block size 16). The last byte `n` must be 1..16 and the last `n` bytes must all equal `n`; otherwise the error is `invalid padding`. A plaintext whose length is a multiple of 16 carries a full block of padding.

The result is bytes; the text fields below are UTF-8.

## 4. Login

Request: `POST <identity_url>/identity/connect/token`, where `identity_url` defaults to `https://identity.bitwarden.com` (US cloud; the EU cloud is `https://identity.bitwarden.eu`; a self-hosted server has its own).

Headers: `Content-Type: application/x-www-form-urlencoded`, `Accept: application/json`. Server versions may log a client name header, for example `Bitwarden-Client-Name`; the author's understanding is that none is required.

Form fields (URL-encoded):

| Field | Value |
| --- | --- |
| `scope` | `api.secrets` |
| `client_id` | the token's `<id>` |
| `client_secret` | the token's `<secret>` |
| `grant_type` | `client_credentials` |

Response `200` with a JSON object, of which the client uses:

| Field | Type | Use |
| --- | --- | --- |
| `access_token` | string | the bearer token for the API |
| `expires_in` | integer | lifetime in seconds from the response |
| `encrypted_payload` | string | an EncString type 2 |

Other fields (`token_type`, `scope`, and so on) are ignored. A missing or empty `access_token`, a missing or non-positive `expires_in` or a missing `encrypted_payload` is the error `login response incomplete` (name the field).

The `encrypted_payload` is decrypted with the token key of section 2, as in section 3. The plaintext is a JSON object whose field `encryptionKey` is a base64 string. It decodes to exactly **64 bytes**: the *organization key*. Its first 32 bytes are the AES key and the last 32 the HMAC key; no further derivation is done. Any other length, or a missing field, is the error `login payload invalid`.

Any answer other than `200` is the error `login failed: status <code>`; the body is not included in the error (it can echo the credentials).

## 5. Reading a secret

Request: `GET <api_url>/secrets/<secret id>`, where `api_url` defaults to `https://api.bitwarden.com` (EU: `https://api.bitwarden.eu`) and the id is the secret's UUID, which the client path-escapes.

Header: `Authorization: Bearer <access_token>`, `Accept: application/json`.

Response `200`, a JSON object with these fields:

| Field | Encrypted | Notes |
| --- | --- | --- |
| `id` | no | the secret's UUID |
| `organizationId` | no | |
| `projectId` | no | may be `null` |
| `key` | yes | EncString, the secret's name |
| `value` | yes | EncString, the secret's value |
| `note` | yes | EncString, may be empty |
| `creationDate`, `revisionDate` | no | RFC 3339 timestamps |

`key`, `value` and `note` are EncStrings of type 2 under the organization key from section 4 (not the token key); the client needs only `value`. It decrypts `value` as in section 3 and returns the UTF-8 text. A missing or empty `value` is the error `secret response incomplete`. A `value` that is not valid UTF-8 is the error `secret value is not text`.

An answer of `404` is `secret not found`; `403` is `access denied`; both error texts may include the secret id, never the value or the token. Any other non-`200` answer other than `401` is `secret request failed: status <code>`.

## 6. Expiry and relogin

- The client keeps the `access_token`, the organization key and the expiry time `now + expires_in` (`now` taken when the response arrived).
- A login is due when no token is held or `now >= expiry - 60 s`; the margin is one minute, so a request does not start with a token about to die. The login is done before the request.
- A `401` answer to a secret request means the token died early: log in again once and repeat the request once. A second `401` is the error `unauthorized`; no further retry.
- A failed login is not retried within the same call.
- Concurrent callers share one login.
- The organization key and the bearer token are kept in memory only and never logged.

## 7. Errors

| Case | Error |
| --- | --- |
| token is not `0.<uuid>.<secret>:<16-byte base64>` | `malformed access token` |
| login answer is not 200 | `login failed: status <code>` |
| login answer lacks a field | `login response incomplete` |
| payload not a JSON with a 64-byte `encryptionKey` | `login payload invalid` |
| EncString not of the form in section 3 | `malformed encstring` |
| EncString type other than 2 | `unsupported encstring type` |
| MAC differs | `wrong MAC` |
| padding invalid | `invalid padding` |
| secret answer 401 after relogin | `unauthorized` |
| secret answer 403 / 404 | `access denied` / `secret not found` |
| other non-200 secret answer | `secret request failed: status <code>` |
| `value` missing or empty | `secret response incomplete` |

An implementation uses distinct error values for these cases so tests can tell them apart. No error contains the access token, the client secret, a key, or a decrypted value.

## 8. Vectors

All made by the script in section 9; every value can be reproduced with it. Hex is lower case.

### 8.1 Token to keys

```
token  0.11111111-2222-3333-4444-555555555555.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA:AAECAwQFBgcICQoLDA0ODw==
id     11111111-2222-3333-4444-555555555555
secret AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA   (30 times "A")
seed   000102030405060708090a0b0c0d0e0f
prk    aede2863d74bdce145335a8701313556d2d0f67bde50db6b37d8ceb2ae232e6b
enc    565621a407eea6fe20ca2b3b6518635fa1ba327c3f010dc8e522a29e4c93d14b
mac    8a18e3c2c6f3b33cc8e7f2b0a4ede285ee766ab9dbb76d35fe01104269ad0f99
```

### 8.2 Login payload to organization key

The `encrypted_payload` (token key above):

```
2.ICEiIyQlJicoKSorLC0uLw==|a1j9IjR+pMjH/dorWl+6OGIPMnwDiCyaRe4PQ1XcE1LMUKVqHCZe+p5M7UJu6Mn0YUjHnnb0BFvIlprWMf8+eigGtKE6JR+cn37I5rij86fNgJbOue1GCrcAyKDMS4Whvhk+h0K4F/V0zoQCqrJdOg==|/l4MGWKCAeZYKBl16m73+migGv5aKAufp9YYDkhiA7o=
```

IV `202122232425262728292a2b2c2d2e2f`. Plaintext (compact JSON, 108 bytes):

```
{"encryptionKey":"gIGCg4SFhoeIiYqLjI2Oj5CRkpOUlZaXmJmam5ydnp+goaKjpKWmp6ipqqusra6vsLGys7S1tre4ubq7vL2+vw=="}
```

The organization key is the 64 bytes `80 81 82 ... bf` (each byte one more than the last): AES key `808182...9f`, MAC key `a0a1a2...bf`.

### 8.3 Secret field to plaintext

With the organization key above:

```
value  2.QEFCQ0RFRkdISUpLTE1OTw==|MlhyzTjlTPf4DR4pBiBjRg==|lBbRdFuwVj7dEi141fKJ0FYBiFck9W+0rn22nMCUdcM=
  -> "s3cr3t-value"
key    2.UFFSU1RVVldYWVpbXF1eXw==|wZbQInq2Mfx6hexbZTFVVg==|DZ5D8z6z2QEy0AuiZsED/Rg1Jb+tzLZyrRPbcmldedw=
  -> "DB_PASSWORD"
```

A plaintext of exactly 16 bytes, which gets a full padding block (the data field is 32 bytes):

```
2.YGFiY2RlZmdoaWprbG1ubw==|hJGgxaVG0Cco+DgbCFigkQT7vFCamSokUXbRfXF3Fz8=|CnyODvBnVcY6zkoEyIXuTce5xIu4n87i0fWEmT/Dsaw=
  -> "0123456789abcdef"
```

### 8.4 Wrong MAC

The `value` above with the last bit of the MAC flipped must fail with `wrong MAC`, before any decryption:

```
2.QEFCQ0RFRkdISUpLTE1OTw==|MlhyzTjlTPf4DR4pBiBjRg==|lBbRdFuwVj7dEi141fKJ0FYBiFck9W+0rn22nMCUdcI=
```

### 8.5 Malformed token cases

Each is `malformed access token`: version `1.` in place of `0.`; the key part `AAECAwQFBgcICQoLDA0O` (14 bytes); no `:`; `id` not a UUID.

## 9. Generating the vectors

Save as `vec.py` and run `python3 -I vec.py`; it needs Python 3 and the `cryptography` package, which supplies AES-CBC and PKCS#7. HMAC and HKDF are computed from `hmac` and `hashlib` so they are visible.

```python
import base64, hmac, hashlib, json
from cryptography.hazmat.primitives import padding
from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes
b64 = lambda b: base64.b64encode(b).decode()

def hkdf_expand(prk, info, n):
    out, t, i = b"", b"", 1
    while len(out) < n:
        t = hmac.new(prk, t + info + bytes([i]), hashlib.sha256).digest(); out += t; i += 1
    return out[:n]

def derive(seed16):
    prk = hmac.new(b"bitwarden-accesstoken", seed16, hashlib.sha256).digest()
    okm = hkdf_expand(prk, b"sm-access-token", 64)
    return okm[:32], okm[32:]

def encrypt(enc, mac, iv, pt):
    p = padding.PKCS7(128).padder(); d = p.update(pt) + p.finalize()
    e = Cipher(algorithms.AES(enc), modes.CBC(iv)).encryptor(); ct = e.update(d) + e.finalize()
    m = hmac.new(mac, iv + ct, hashlib.sha256).digest()
    return f"2.{b64(iv)}|{b64(ct)}|{b64(m)}"

seed = bytes(range(16))
cid = "11111111-2222-3333-4444-555555555555"
secret = "A" * 30
token = f"0.{cid}.{secret}:{b64(seed)}"
enc, mac = derive(seed)
print("token", token)
print("seed hex", seed.hex())
print("prk", hmac.new(b"bitwarden-accesstoken", seed, hashlib.sha256).digest().hex())
print("enc", enc.hex()); print("mac", mac.hex())
orgkey = bytes(range(0x80, 0xC0))
payload = json.dumps({"encryptionKey": b64(orgkey)}, separators=(",", ":")).encode()
print("payload", payload.decode())
lp = encrypt(enc, mac, bytes(range(0x20, 0x30)), payload)
print("login", lp)
oenc, omac = orgkey[:32], orgkey[32:]
print("orgkey b64", b64(orgkey))
val = encrypt(oenc, omac, bytes(range(0x40, 0x50)), b"s3cr3t-value")
print("value", val)
key = encrypt(oenc, omac, bytes(range(0x50, 0x60)), b"DB_PASSWORD")
print("key", key)
# wrong mac: flip last byte of mac
parts = val[2:].split("|"); m = bytearray(base64.b64decode(parts[2])); m[-1] ^= 1
print("badmac", f"2.{parts[0]}|{parts[1]}|{b64(bytes(m))}")
# empty/block-boundary plaintext: 16 bytes
print("val16", encrypt(oenc, omac, bytes(range(0x60, 0x70)), b"0123456789abcdef"))
```

The HKDF steps can be cross-checked with `openssl` (the seed is written as raw bytes with `perl`):

```sh
PRK=$(perl -e 'print pack("H*", "000102030405060708090a0b0c0d0e0f")' \
  | openssl dgst -sha256 -mac HMAC -macopt key:bitwarden-accesstoken -r | cut -d' ' -f1)
T1=$(printf 'sm-access-token\001' | openssl dgst -sha256 -mac HMAC -macopt hexkey:$PRK -r | cut -d' ' -f1)   # enc
(perl -e 'print pack("H*", "'$T1'")'; printf 'sm-access-token\002') \
  | openssl dgst -sha256 -mac HMAC -macopt hexkey:$PRK -r | cut -d' ' -f1   # mac
```

The appended bytes `0x01` and `0x02` are the HKDF block counters. A ciphertext is decrypted by hand, after the MAC check, with
`openssl enc -d -aes-256-cbc -K <key hex> -iv <iv hex> -in data.bin`.
