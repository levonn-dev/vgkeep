package jwtauth_test

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/levonn-dev/vgkeep/libs/go/jwtauth"
)

func TestSigningMethodMLDSA44_SignVerify(t *testing.T) {
	pub, priv := genKey(t)
	m := jwtauth.SigningMethodMLDSA44
	if m.Alg() != "ML-DSA-44" {
		t.Fatalf("Alg = %q, want ML-DSA-44", m.Alg())
	}
	const input = "header.payload"
	sig, err := m.Sign(input, priv)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if len(sig) != mldsa.MLDSA44SignatureSize {
		t.Fatalf("signature is %d bytes, want %d", len(sig), mldsa.MLDSA44SignatureSize)
	}
	if err := m.Verify(input, sig, pub); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := m.Verify("header.tampered", sig, pub); err == nil {
		t.Fatal("signature must not verify over different input")
	}
}

// TestSigningMethodMLDSA44_KeyTypes pins that only ML-DSA-44 keys are usable: another
// parameter set or a classical key is a key-type error, never a silent fallback.
func TestSigningMethodMLDSA44_KeyTypes(t *testing.T) {
	_, priv := genKey(t)
	priv65, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := jwtauth.SigningMethodMLDSA44
	sig, err := m.Sign("a.b", priv)
	if err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]any{"ML-DSA-65 private": priv65, "Ed25519 private": edPriv, "public key": priv.PublicKey()} {
		if _, err := m.Sign("a.b", key); err == nil {
			t.Fatalf("Sign with %s: want error", name)
		}
	}
	for name, key := range map[string]any{"ML-DSA-65 public": priv65.PublicKey(), "Ed25519 public": edPub, "private key": priv} {
		if err := m.Verify("a.b", sig, key); err == nil {
			t.Fatalf("Verify with %s: want error", name)
		}
	}
}

// TestSigningMethodMLDSA44_Registered pins that the JWT parser resolves the alg header.
func TestSigningMethodMLDSA44_Registered(t *testing.T) {
	_, priv := genKey(t)
	tok := jwt.NewWithClaims(jwtauth.SigningMethodMLDSA44, jwt.MapClaims{"sub": "u"})
	raw, err := tok.SignedString(priv)
	if err != nil {
		t.Fatal(err)
	}
	parsed, parts, err := jwt.NewParser().ParseUnverified(raw, jwt.MapClaims{})
	if err != nil {
		t.Fatalf("ParseUnverified: %v", err)
	}
	if parsed.Method.Alg() != "ML-DSA-44" || len(parts) != 3 || strings.Contains(parts[2], "=") {
		t.Fatalf("alg %q, parts %d", parsed.Method.Alg(), len(parts))
	}
}
