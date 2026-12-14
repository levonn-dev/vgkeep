// Package session defines the browser session: the refresh token sealed
// into the cookie, the access token sealed into its cache entry, unverified
// claim extraction, and context plumbing. Claims are parsed WITHOUT
// signature verification on purpose: both seals are AES-GCM under the bff's
// own key, so anything that opens is something this service sealed;
// signature verification stays in the downstream services' jwtauth middleware.
package session

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Session is a signed-in browser's token pair: the refresh token rides the
// cookie, the access token lives in the cache under RefreshKey(RefreshToken).
type Session struct {
	AccessToken  string
	RefreshToken string
}

// Claims are the access-token fields the bff needs.
type Claims struct {
	Sub string
	JTI string
	Exp time.Time
}

// ParseClaims extracts sub/jti/exp without verifying the signature; the payload is decoded
// directly so no signature algorithm has to be known here.
func ParseClaims(accessToken string) (Claims, error) {
	parts := strings.Split(accessToken, ".")
	if len(parts) != 3 {
		return Claims{}, errors.New("session: parse access token: not a compact JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, fmt.Errorf("session: parse access token: %w", err)
	}
	var mc jwt.MapClaims
	if err := json.Unmarshal(payload, &mc); err != nil {
		return Claims{}, fmt.Errorf("session: parse access token: %w", err)
	}
	sub, _ := mc["sub"].(string)
	jti, _ := mc["jti"].(string)
	exp, err := mc.GetExpirationTime()
	if err != nil || exp == nil || sub == "" || jti == "" {
		return Claims{}, errors.New("session: access token missing sub, jti, or exp")
	}
	return Claims{Sub: sub, JTI: jti, Exp: exp.Time}, nil
}

// RefreshKey derives the refresh-coordination cache key; hashed so the raw token never appears as a key.
func RefreshKey(refreshToken string) string {
	sum := sha256.Sum256([]byte(refreshToken))
	return hex.EncodeToString(sum[:])
}

type ctxKey struct{}

type ctxValue struct {
	Session Session
	Claims  Claims
}

// NewContext attaches the authenticated session to the request context.
func NewContext(ctx context.Context, s Session, c Claims) context.Context {
	return context.WithValue(ctx, ctxKey{}, ctxValue{Session: s, Claims: c})
}

// FromContext returns the session placed by the auth middleware.
func FromContext(ctx context.Context) (Session, Claims, bool) {
	v, ok := ctx.Value(ctxKey{}).(ctxValue)
	return v.Session, v.Claims, ok
}
