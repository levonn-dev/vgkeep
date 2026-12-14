// Package jwtauthtest mints real, validator-accepted vgkeep access tokens for tests: an
// in-process ML-DSA-44 key and JWKS server stand in for the auth service, so a suite can drive
// its real jwtauth middleware without one running.
package jwtauthtest

import (
	"crypto/mldsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/levonn-dev/vgkeep/libs/go/jwtauth"
)

// Issuer and Audience are the iss/aud pair every minted token and Validator agree on. Fixed,
// not a NewEnv parameter, since the auth service is the only real issuer and audience.
const (
	Issuer   = "vgkeep-auth"
	Audience = "vgkeep"
)

// kid identifies Env's one signing key in the JWKS document; any fixed string works.
const kid = "test-key"

// Env is an in-process JWKS server plus the ML-DSA-44 key it serves: real signatures, verified
// through the real jwtauth.Validator, no auth service required. Cheap to build, so a fresh Env
// per test is the norm.
type Env struct {
	// Validator is wired to this Env's JWKS server and Issuer/Audience: hand it to jwtauth's
	// middleware, or call Validate directly.
	Validator *jwtauth.Validator

	priv *mldsa.PrivateKey
}

// NewEnv generates an ML-DSA-44 key, serves its public half as a JWKS document from an httptest
// server for the life of t, and returns an Env whose Validator accepts Token/ServiceToken output.
func NewEnv(t *testing.T) *Env {
	t.Helper()
	priv, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	jwks, err := json.Marshal(map[string]any{
		"keys": []map[string]string{{
			"kty": "AKP", "alg": jwtauth.AlgMLDSA44, "kid": kid,
			"pub": base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	}))
	t.Cleanup(srv.Close)
	return &Env{
		Validator: jwtauth.NewValidator(srv.URL, Issuer, Audience),
		priv:      priv,
	}
}

// Token mints a valid access token for sub carrying roles. Called with no roles it mints a
// roleless token (zero variadic args is nil, not []string{"user"}); callers pick their own default.
func (e *Env) Token(t *testing.T, sub string, roles ...string) string {
	t.Helper()
	now := time.Now()
	return e.sign(t, jwt.MapClaims{
		"sub": sub, "iss": Issuer, "aud": Audience,
		"jti": uuid.NewString(), "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"roles": roles,
	})
}

// ServiceToken mints a valid access token carrying token_use=service (no roles) for sub,
// mirroring auth's internal service-token endpoint for machine credentials.
func (e *Env) ServiceToken(t *testing.T, sub string) string {
	t.Helper()
	now := time.Now()
	return e.sign(t, jwt.MapClaims{
		"sub": sub, "iss": Issuer, "aud": Audience,
		"jti": uuid.NewString(), "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"token_use": jwtauth.TokenUseService,
	})
}

func (e *Env) sign(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwtauth.SigningMethodMLDSA44, claims)
	tok.Header["kid"] = kid
	s, err := tok.SignedString(e.priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
