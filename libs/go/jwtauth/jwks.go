// Package jwtauth validates vgkeep access JWTs (ML-DSA-44, kid-aware
// JWKS) and provides auth/role middleware. It never mints tokens;
// that is the auth service's job.
package jwtauth

import (
	"context"
	"crypto/mldsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type jwksDoc struct {
	Keys []struct {
		Kty string `json:"kty"`
		Alg string `json:"alg"`
		Kid string `json:"kid"`
		Pub string `json:"pub"`
	} `json:"keys"`
}

type keyCache struct {
	url        string
	hc         *http.Client
	minRefetch time.Duration

	mu        sync.Mutex
	keys      map[string]*mldsa.PublicKey
	lastFetch time.Time
}

func newKeyCache(url string, minRefetch time.Duration) *keyCache {
	return &keyCache{
		url:        url,
		hc:         &http.Client{Timeout: 5 * time.Second},
		minRefetch: minRefetch,
		keys:       map[string]*mldsa.PublicKey{},
	}
}

// get returns the key for kid, refetching the JWKS at most once per minRefetch window when kid
// is unknown (covers rotation without flooding auth with bad kids). The fetch happens under
// the mutex deliberately: concurrent validations serialize behind one upstream call (anti-stampede).
func (c *keyCache) get(ctx context.Context, kid string) (*mldsa.PublicKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, ok := c.keys[kid]; ok {
		return k, nil
	}
	if time.Since(c.lastFetch) < c.minRefetch {
		return nil, fmt.Errorf("jwtauth: unknown kid %q", kid)
	}
	if err := c.fetchLocked(ctx); err != nil {
		return nil, err
	}
	if k, ok := c.keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("jwtauth: unknown kid %q after refetch", kid)
}

func (c *keyCache) fetchLocked(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("jwtauth: fetch jwks: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jwtauth: jwks status %d", resp.StatusCode)
	}
	var doc jwksDoc
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return fmt.Errorf("jwtauth: decode jwks: %w", err)
	}
	keys := map[string]*mldsa.PublicKey{}
	for _, k := range doc.Keys {
		// Entries this build cannot verify are skipped one by one, never fatal to the set.
		if k.Kty != "AKP" || k.Alg != AlgMLDSA44 {
			continue
		}
		raw, err := base64.RawURLEncoding.DecodeString(k.Pub)
		if err != nil {
			continue
		}
		pub, err := mldsa.NewPublicKey(mldsa.MLDSA44(), raw)
		if err != nil {
			continue
		}
		keys[k.Kid] = pub
	}
	c.keys = keys
	c.lastFetch = time.Now()
	return nil
}
