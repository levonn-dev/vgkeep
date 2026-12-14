package jwtauth

import (
	"crypto/mldsa"

	"github.com/golang-jwt/jwt/v5"
)

// AlgMLDSA44 is the JWS algorithm name for ML-DSA-44 (RFC 9964).
const AlgMLDSA44 = "ML-DSA-44"

// SigningMethodMLDSA44 signs with a *mldsa.PrivateKey and verifies with a *mldsa.PublicKey,
// ML-DSA-44 parameters only, over the JWS signing input with an empty context.
var SigningMethodMLDSA44 jwt.SigningMethod = signingMethodMLDSA44{}

type signingMethodMLDSA44 struct{}

func init() {
	jwt.RegisterSigningMethod(AlgMLDSA44, func() jwt.SigningMethod { return SigningMethodMLDSA44 })
}

func (signingMethodMLDSA44) Alg() string { return AlgMLDSA44 }

func (signingMethodMLDSA44) Sign(signingString string, key any) ([]byte, error) {
	priv, ok := key.(*mldsa.PrivateKey)
	if !ok || priv.PublicKey().Parameters() != mldsa.MLDSA44() {
		return nil, jwt.ErrInvalidKeyType
	}
	return priv.Sign(nil, []byte(signingString), nil)
}

func (signingMethodMLDSA44) Verify(signingString string, sig []byte, key any) error {
	pub, ok := key.(*mldsa.PublicKey)
	if !ok || pub.Parameters() != mldsa.MLDSA44() {
		return jwt.ErrInvalidKeyType
	}
	if err := mldsa.Verify(pub, []byte(signingString), sig, nil); err != nil {
		return jwt.ErrSignatureInvalid
	}
	return nil
}
