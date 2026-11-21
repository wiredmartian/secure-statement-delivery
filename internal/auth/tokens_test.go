package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

var testKey = []byte("0123456789abcdef0123456789abcdef")

func TestAccessTokenRoundTrip(t *testing.T) {
	ti := NewTokenIssuer(testKey, "test", 15*time.Minute)
	uid, sid := uuid.New(), uuid.New()

	tok, exp, err := ti.Issue(uid, sid)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(exp); d < 14*time.Minute || d > 15*time.Minute {
		t.Fatalf("unexpected expiry in %v", d)
	}
	p, err := ti.Parse(tok)
	if err != nil {
		t.Fatal(err)
	}
	if p.UserID != uid || p.SessionID != sid {
		t.Fatalf("got %+v", p)
	}
}

func TestAccessTokenRejected(t *testing.T) {
	ti := NewTokenIssuer(testKey, "test", 15*time.Minute)
	valid, _, _ := ti.Issue(uuid.New(), uuid.New())

	expired := NewTokenIssuer(testKey, "test", time.Minute)
	expired.now = func() time.Time { return time.Now().Add(-time.Hour) }
	expiredTok, _, _ := expired.Issue(uuid.New(), uuid.New())

	otherKey, _, _ := NewTokenIssuer([]byte("ffffffffffffffffffffffffffffffff"), "test", time.Minute).Issue(uuid.New(), uuid.New())
	otherIssuer, _, _ := NewTokenIssuer(testKey, "someone-else", time.Minute).Issue(uuid.New(), uuid.New())

	none := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"sub": uuid.NewString(), "sid": uuid.NewString(), "iss": "test", "aud": "test",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	})
	noneTok, _ := none.SignedString(jwt.UnsafeAllowNoneSignatureType)

	for name, tok := range map[string]string{
		"expired":      expiredTok,
		"wrong key":    otherKey,
		"wrong issuer": otherIssuer,
		"alg none":     noneTok,
		"tampered":     valid[:len(valid)-2] + "xx",
		"garbage":      "not.a.jwt",
	} {
		if _, err := ti.Parse(tok); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
}

func TestRefreshTokenHashing(t *testing.T) {
	raw, hash, err := newRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 43 {
		t.Fatalf("expected 43-char base64url token, got %d", len(raw))
	}
	if string(hashRefreshToken(raw)) != string(hash) {
		t.Fatal("hash must be deterministic")
	}
	raw2, _, _ := newRefreshToken()
	if raw == raw2 {
		t.Fatal("tokens must be random")
	}
}
