package session

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
)

// CookieName's __Host- prefix guarantees Secure, Path=/, no Domain, so a
// compromised sibling subdomain can't set or overwrite it; localhost accepts it too, for dev.
const CookieName = "__Host-vg_session"

// sessionAAD and accessAAD domain-separate the two seals via GCM's AAD, so a blob sealed
// for one purpose can't replay as the other; changing a label invalidates every live value under it.
const (
	sessionAAD = "vg_session/v2"
	accessAAD  = "vg_access/v1"
)

// Codec seals tokens with AES-256-GCM: the refresh token into the cookie value, the access
// token into its cache entry. The sealed form is base64url(nonce || ciphertext).
type Codec struct {
	aead   cipher.AEAD
	secure bool
}

// NewCodec builds a Codec from a base64 (std) encoded 32-byte key.
func NewCodec(keyB64 string, secure bool) (*Codec, error) {
	key, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil {
		return nil, fmt.Errorf("session: decode cookie key: %w", err)
	}
	if len(key) != 32 {
		return nil, errors.New("session: cookie key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("session: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("session: gcm: %w", err)
	}
	return &Codec{aead: aead, secure: secure}, nil
}

// SealRefresh encrypts a refresh token into a cookie value.
func (c *Codec) SealRefresh(refreshToken string) (string, error) {
	return c.seal(refreshToken, sessionAAD)
}

// OpenRefresh decrypts a cookie value. Any error means "no session": expired
// keys, tampering, and garbage all look the same to the caller.
func (c *Codec) OpenRefresh(value string) (string, error) {
	return c.open(value, sessionAAD)
}

// SealAccess encrypts an access token for its cache entry.
func (c *Codec) SealAccess(accessToken string) (string, error) {
	return c.seal(accessToken, accessAAD)
}

// OpenAccess decrypts a cached access token; any error means "no usable token".
func (c *Codec) OpenAccess(value string) (string, error) {
	return c.open(value, accessAAD)
}

func (c *Codec) seal(token, aad string) (string, error) {
	if token == "" {
		return "", errors.New("session: empty token")
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("session: nonce: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(token), []byte(aad))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (c *Codec) open(value, aad string) (string, error) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return "", fmt.Errorf("session: decode: %w", err)
	}
	if len(raw) < c.aead.NonceSize() {
		return "", errors.New("session: sealed value too short")
	}
	nonce, ct := raw[:c.aead.NonceSize()], raw[c.aead.NonceSize():]
	plain, err := c.aead.Open(nil, nonce, ct, []byte(aad))
	if err != nil {
		return "", fmt.Errorf("session: open: %w", err)
	}
	if len(plain) == 0 {
		return "", errors.New("session: sealed payload missing token")
	}
	return string(plain), nil
}

// Cookie wraps a sealed value in the session cookie. maxAge is seconds
// (the refresh token's remaining life, so cookie and session expire together).
func (c *Codec) Cookie(sealed string, maxAge int) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure follows the codec setting (false only in dev)
		Name:     CookieName,
		Value:    sealed,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   c.secure,
		SameSite: http.SameSiteLaxMode,
	}
}

// ClearCookie expires the session cookie immediately.
func (c *Codec) ClearCookie() *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure follows the codec setting (false only in dev)
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   c.secure,
		SameSite: http.SameSiteLaxMode,
	}
}

// StateCookieName binds an OAuth state value to the browser that started
// the flow; Callback requires a match before consuming the code (login CSRF defense, RFC 9700 SS 4.7).
const StateCookieName = "__Host-vg_oauth_state"

// StateCookie wraps state in the OAuth state-binding cookie; maxAge (seconds) must not exceed auth's state TTL.
func (c *Codec) StateCookie(state string, maxAge int) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure follows the codec setting (false only in dev)
		Name:     StateCookieName,
		Value:    state,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   c.secure,
		SameSite: http.SameSiteLaxMode,
	}
}

// ClearStateCookie expires the OAuth state-binding cookie immediately.
func (c *Codec) ClearStateCookie() *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure follows the codec setting (false only in dev)
		Name:     StateCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   c.secure,
		SameSite: http.SameSiteLaxMode,
	}
}
