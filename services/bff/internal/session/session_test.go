package session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testKey = "dmctY29sbGVjdC1kZXYtY29va2llLWtleS0wMDAwMDE=" // base64 of 32 ascii bytes

func mintTestJWT(t *testing.T, sub, jti string, exp time.Time) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": sub, "jti": jti, "exp": exp.Unix(), "iss": "test",
	})
	s, err := tok.SignedString([]byte("irrelevant"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestParseClaims(t *testing.T) {
	exp := time.Now().Add(5 * time.Minute).Truncate(time.Second)
	c, err := ParseClaims(mintTestJWT(t, "user-1", "jti-1", exp))
	if err != nil {
		t.Fatal(err)
	}
	if c.Sub != "user-1" || c.JTI != "jti-1" || !c.Exp.Equal(exp) {
		t.Fatalf("claims = %+v", c)
	}
}

func TestParseClaimsRejectsGarbage(t *testing.T) {
	for _, in := range []string{"", "not-a-jwt", "a.b.c"} {
		if _, err := ParseClaims(in); err == nil {
			t.Fatalf("want error for %q", in)
		}
	}
}

func TestParseClaimsRejectsMissingFields(t *testing.T) {
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "x"})
	s, _ := tok.SignedString([]byte("k"))
	if _, err := ParseClaims(s); err == nil {
		t.Fatal("want error for missing exp/jti")
	}
}

// TestParseClaimsIgnoresAlgorithm pins that claim extraction never depends on which signature
// algorithms this binary knows: the bff reads claims, it does not verify.
func TestParseClaimsIgnoresAlgorithm(t *testing.T) {
	exp := time.Now().Add(5 * time.Minute).Truncate(time.Second)
	enc := base64.RawURLEncoding.EncodeToString
	raw := enc([]byte(`{"alg":"ML-DSA-44","kid":"k1","typ":"JWT"}`)) + "." +
		enc([]byte(`{"sub":"user-1","jti":"jti-1","exp":`+strconv.FormatInt(exp.Unix(), 10)+`}`)) + "." +
		enc(make([]byte, 2420))
	c, err := ParseClaims(raw)
	if err != nil {
		t.Fatalf("ParseClaims: %v", err)
	}
	if c.Sub != "user-1" || c.JTI != "jti-1" || !c.Exp.Equal(exp) {
		t.Fatalf("claims = %+v", c)
	}
}

func TestCodecRoundTrip(t *testing.T) {
	codec, err := NewCodec(testKey, true)
	if err != nil {
		t.Fatal(err)
	}
	for name, pair := range map[string]struct {
		seal func(string) (string, error)
		open func(string) (string, error)
	}{
		"refresh": {codec.SealRefresh, codec.OpenRefresh},
		"access":  {codec.SealAccess, codec.OpenAccess},
	} {
		sealed, err := pair.seal("token-value")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, err := pair.open(sealed)
		if err != nil || out != "token-value" {
			t.Fatalf("%s roundtrip = %q, %v", name, out, err)
		}
		// Two seals of the same token differ (random nonce).
		sealed2, _ := pair.seal("token-value")
		if sealed == sealed2 {
			t.Fatalf("%s seals should be nonce-randomized", name)
		}
	}
}

// TestCodecSealsAreDomainSeparated pins that a value sealed for the cache never opens as
// a cookie and a cookie never opens as a cached access token.
func TestCodecSealsAreDomainSeparated(t *testing.T) {
	codec, _ := NewCodec(testKey, true)
	access, _ := codec.SealAccess("token")
	refresh, _ := codec.SealRefresh("token")
	if _, err := codec.OpenRefresh(access); err == nil {
		t.Fatal("a sealed access token opened as a session cookie")
	}
	if _, err := codec.OpenAccess(refresh); err == nil {
		t.Fatal("a session cookie opened as a sealed access token")
	}
}

// TestOpenRefreshRejectsTokenPairCookies pins that a cookie in the earlier layout (a JSON
// token pair sealed under the vg_session/v1 label) no longer opens: its holder signs in again.
func TestOpenRefreshRejectsTokenPairCookies(t *testing.T) {
	codec, _ := NewCodec(testKey, true)
	nonce := make([]byte, codec.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	sealed := codec.aead.Seal(nonce, nonce, []byte(`{"a":"access","r":"refresh"}`), []byte("vg_session/v1"))
	if _, err := codec.OpenRefresh(base64.RawURLEncoding.EncodeToString(sealed)); err == nil {
		t.Fatal("a token-pair cookie must not open")
	}
}

func TestCodecRejectsEmptyTokens(t *testing.T) {
	codec, _ := NewCodec(testKey, true)
	for name, seal := range map[string]func(string) (string, error){"refresh": codec.SealRefresh, "access": codec.SealAccess} {
		if _, err := seal(""); err == nil {
			t.Fatalf("%s: sealing an empty token must fail", name)
		}
	}
}

func TestCodecRejectsTampering(t *testing.T) {
	codec, _ := NewCodec(testKey, true)
	sealed, _ := codec.SealRefresh("refresh-token")
	// Flip a byte in the middle of the ciphertext (past the 12-byte nonce, deterministic regardless of case).
	mid := len(sealed) / 2
	flipped := sealed[:mid] + string(rune(sealed[mid]^1)) + sealed[mid+1:]
	for _, bad := range []string{
		"",
		"AAAA",
		sealed[:len(sealed)-2] + "zz",
		flipped,
	} {
		if _, err := codec.OpenRefresh(bad); err == nil {
			t.Fatalf("want error for tampered value %q", bad[:min(8, len(bad))])
		}
	}
	other, _ := NewCodec("b3RoZXIta2V5LW90aGVyLWtleS1vdGhlci1rZXktMDE=", true) // different 32 bytes
	if _, err := other.OpenRefresh(sealed); err == nil {
		t.Fatal("want error opening with a different key")
	}
}

func TestNewCodecValidatesKey(t *testing.T) {
	if _, err := NewCodec("dG9vLXNob3J0", true); err == nil { // "too-short"
		t.Fatal("want error for short key")
	}
	if _, err := NewCodec("%%%not-base64%%%", true); err == nil {
		t.Fatal("want error for bad base64")
	}
}

func TestCookieAttributes(t *testing.T) {
	codec, _ := NewCodec(testKey, true)
	ck := codec.Cookie("sealed-value", 3600)
	if ck.Name != CookieName || ck.Value != "sealed-value" || ck.MaxAge != 3600 {
		t.Fatalf("cookie = %+v", ck)
	}
	if !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" {
		t.Fatalf("cookie attributes = %+v", ck)
	}
	cleared := codec.ClearCookie()
	if cleared.MaxAge != -1 || cleared.Value != "" || !cleared.HttpOnly {
		t.Fatalf("clear cookie = %+v", cleared)
	}

	insecure, _ := NewCodec(testKey, false)
	if insecure.Cookie("v", 1).Secure {
		t.Fatal("secure flag should follow the codec setting")
	}
}

func TestRefreshKeyIsStableAndOpaque(t *testing.T) {
	a, b := RefreshKey("token-a"), RefreshKey("token-a")
	if a != b {
		t.Fatal("RefreshKey must be deterministic")
	}
	if a == "token-a" || len(a) != 64 {
		t.Fatalf("RefreshKey should be a hex sha256, got %q", a)
	}
	if RefreshKey("token-b") == a {
		t.Fatal("distinct tokens must map to distinct keys")
	}
}

func TestContextRoundTrip(t *testing.T) {
	ctx := context.Background()
	if _, _, ok := FromContext(ctx); ok {
		t.Fatal("empty context must not contain a session")
	}
	s := Session{AccessToken: "a", RefreshToken: "r"}
	c := Claims{Sub: "u", JTI: "j", Exp: time.Now()}
	got, gotC, ok := FromContext(NewContext(ctx, s, c))
	if !ok || got != s || gotC.Sub != c.Sub || gotC.JTI != c.JTI {
		t.Fatalf("got %+v %+v ok=%v", got, gotC, ok)
	}
}

// TestOpenRejectsNonCanonicalBase64 confirms Open uses Strict() decoding:
// a padded-URLEncoding re-encoding a non-strict decoder would accept, Open must reject.
func TestOpenRejectsNonCanonicalBase64(t *testing.T) {
	codec, _ := NewCodec(testKey, true)
	sealed, _ := codec.SealRefresh("r")
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil {
		t.Fatal(err)
	}
	padded := base64.URLEncoding.EncodeToString(raw)
	if padded != sealed {
		if _, err := codec.OpenRefresh(padded); err == nil {
			t.Fatal("Open accepted a padded base64 variant; decode must be strict/raw")
		}
	}
}

// TestCodecUsesFullKeyWidth asserts AES-256 keying: two keys sharing the
// first 16 bytes but differing in the last 16 must not interop (guards against silent AES-128 truncation).
func TestCodecUsesFullKeyWidth(t *testing.T) {
	keyA := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789ABCDEF"))
	keyB := base64.StdEncoding.EncodeToString([]byte("0123456789abcdefFEDCBA9876543210"))
	ca, err := NewCodec(keyA, true)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := NewCodec(keyB, true)
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := ca.SealRefresh("r")
	if _, err := cb.OpenRefresh(sealed); err == nil {
		t.Fatal("codec ignored the tail of the key (AES-128 downgrade?)")
	}
}

// TestParseClaimsExpEdges pins edge-case exp handling: absent and string exp
// are rejected; a zero or negative exp parses to a past instant without erroring.
func TestParseClaimsExpEdges(t *testing.T) {
	mk := func(exp any) string {
		claims := jwt.MapClaims{"sub": "u", "jti": "j"}
		if exp != nil {
			claims["exp"] = exp
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		s, _ := tok.SignedString([]byte("k"))
		return s
	}
	for _, bad := range []any{nil, "9999"} {
		if _, err := ParseClaims(mk(bad)); err == nil {
			t.Fatalf("want error for exp=%v", bad)
		}
	}
	for _, past := range []int{0, -1} {
		c, err := ParseClaims(mk(past))
		if err != nil {
			t.Fatalf("exp=%d should parse: %v", past, err)
		}
		if !c.Exp.Before(time.Now()) {
			t.Fatalf("exp=%d should be in the past", past)
		}
	}
}
