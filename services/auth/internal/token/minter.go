// Package token signs vgkeep access JWTs and generates opaque refresh tokens; the only
// minting code in the system, every other service validates via the shared jwtauth library.
package token

import (
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/levonn-dev/vgkeep/libs/go/jwtauth"
)

// Minter signs access JWTs (ML-DSA-44) with a kid header derived from the public key, so JWKS consumers can pick the right key without coordination.
type Minter struct {
	key      *mldsa.PrivateKey
	kid      string
	issuer   string
	audience string
	ttl      time.Duration
}

// NewMinter builds a Minter from a base64 (std) 32-byte ML-DSA seed, the JWT_SIGNING_KEY format.
func NewMinter(seedB64, issuer, audience string, ttl time.Duration) (*Minter, error) {
	seed, err := base64.StdEncoding.DecodeString(seedB64)
	if err != nil {
		return nil, fmt.Errorf("token: decode signing seed: %w", err)
	}
	if len(seed) != mldsa.PrivateKeySize {
		return nil, errors.New("token: signing seed must be 32 bytes")
	}
	key, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
	if err != nil {
		return nil, fmt.Errorf("token: signing key: %w", err)
	}
	return &Minter{
		key:      key,
		kid:      KidFor(key.PublicKey()),
		issuer:   issuer,
		audience: audience,
		ttl:      ttl,
	}, nil
}

// KidFor derives a stable key id from a public key: the first 16 hex chars of its SHA-256.
// Every replica derives the same kid for the same key, so registration is naturally idempotent.
func KidFor(pub *mldsa.PublicKey) string {
	sum := sha256.Sum256(pub.Bytes())
	return hex.EncodeToString(sum[:])[:16]
}

func (m *Minter) Kid() string                 { return m.kid }
func (m *Minter) PublicKey() *mldsa.PublicKey { return m.key.PublicKey() }
func (m *Minter) TTL() time.Duration          { return m.ttl }

// Mint signs an access JWT for sub carrying roles and the given jti.
func (m *Minter) Mint(sub string, roles []string, jti string) (string, error) {
	now := time.Now()
	t := jwt.NewWithClaims(jwtauth.SigningMethodMLDSA44, jwt.MapClaims{
		"iss":   m.issuer,
		"aud":   m.audience,
		"sub":   sub,
		"jti":   jti,
		"iat":   now.Unix(),
		"exp":   now.Add(m.ttl).Unix(),
		"roles": roles,
	})
	t.Header["kid"] = m.kid
	return t.SignedString(m.key)
}

// ServiceToken mints the short-lived token this service presents to other vgkeep services:
// token_use=service, no roles, same machine marker as MintService.
func (m *Minter) ServiceToken() (string, error) {
	now := time.Now()
	t := jwt.NewWithClaims(jwtauth.SigningMethodMLDSA44, jwt.MapClaims{
		"iss":       m.issuer,
		"aud":       m.audience,
		"sub":       "svc:auth",
		"jti":       uuid.NewString(),
		"iat":       now.Unix(),
		"exp":       now.Add(m.ttl).Unix(),
		"token_use": jwtauth.TokenUseService,
	})
	t.Header["kid"] = m.kid
	return t.SignedString(m.key)
}

// MintService signs a short-lived machine JWT: no roles, token_use=service marks it apart
// from a user's access token. ttl overrides the minter's default, independent of ACCESS_TOKEN_TTL.
func (m *Minter) MintService(sub string, ttl time.Duration) (string, error) {
	now := time.Now()
	t := jwt.NewWithClaims(jwtauth.SigningMethodMLDSA44, jwt.MapClaims{
		"iss":       m.issuer,
		"aud":       m.audience,
		"sub":       sub,
		"jti":       uuid.NewString(),
		"iat":       now.Unix(),
		"exp":       now.Add(ttl).Unix(),
		"token_use": jwtauth.TokenUseService,
	})
	t.Header["kid"] = m.kid
	return t.SignedString(m.key)
}
