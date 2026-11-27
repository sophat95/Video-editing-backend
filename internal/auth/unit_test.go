package auth

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
)

func TestPasswordHashRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$") {
		t.Fatalf("not argon2id: %s", h)
	}
	if !VerifyPassword(h, "correct horse battery") {
		t.Fatal("valid password rejected")
	}
	if VerifyPassword(h, "wrong") {
		t.Fatal("wrong password accepted")
	}
	if VerifyPassword("garbage", "x") {
		t.Fatal("malformed hash accepted")
	}
}

func TestEncryptDecrypt(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	enc, err := Encrypt(key, "JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decrypt(key, enc)
	if err != nil || got != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("round trip: %q %v", got, err)
	}
	other := make([]byte, 32)
	if _, err := Decrypt(other, enc); err == nil {
		t.Fatal("decrypt with wrong key must fail")
	}
}

func testSigner() Signer {
	return Signer{Secret: []byte(strings.Repeat("s", 32)), Issuer: "http://test", TTL: 15 * time.Minute}
}

func TestJWTIssueAndParse(t *testing.T) {
	s := testSigner()
	tok, _, err := s.Issue(uuid.New(), 3, time.Now(), true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Parse(tok)
	if err != nil || c.TokenVersion != 3 || !c.MFA {
		t.Fatalf("parse: %+v %v", c, err)
	}
}

func TestJWTRejectsAlgNoneAndWrongClaims(t *testing.T) {
	s := testSigner()
	now := time.Now()
	base := Claims{RegisteredClaims: jwt.RegisteredClaims{Issuer: s.Issuer, Audience: jwt.ClaimStrings{AudienceAdmin},
		Subject: uuid.NewString(), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)), ID: uuid.NewString()}}

	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, base).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if _, err := s.Parse(none); err == nil {
		t.Fatal("alg none accepted")
	}
	shop := base
	shop.Audience = jwt.ClaimStrings{"shop"}
	tok, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, shop).SignedString(s.Secret)
	if _, err := s.Parse(tok); err == nil {
		t.Fatal("aud=shop accepted on admin")
	}
	tok, _ = jwt.NewWithClaims(jwt.SigningMethodHS512, base).SignedString(s.Secret)
	if _, err := s.Parse(tok); err == nil {
		t.Fatal("HS512 accepted; algorithm must be pinned")
	}
	expired := base
	expired.ExpiresAt = jwt.NewNumericDate(now.Add(-2 * time.Minute))
	tok, _ = jwt.NewWithClaims(jwt.SigningMethodHS256, expired).SignedString(s.Secret)
	if _, err := s.Parse(tok); err != ErrExpired {
		t.Fatalf("expected ErrExpired, got %v", err)
	}
	tok, _ = jwt.NewWithClaims(jwt.SigningMethodHS256, base).SignedString([]byte(strings.Repeat("x", 32)))
	if _, err := s.Parse(tok); err == nil {
		t.Fatal("wrong secret accepted")
	}
}

func TestTOTPWindow(t *testing.T) {
	k, err := totp.Generate(totp.GenerateOpts{Issuer: TOTPIssuer, AccountName: "ceo@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	code, _ := totp.GenerateCode(k.Secret(), now)
	if !validTOTP(code, k.Secret(), now) {
		t.Fatal("current code rejected")
	}
	if !validTOTP(code, k.Secret(), now.Add(30*time.Second)) {
		t.Fatal("code one step old rejected (skew 1)")
	}
	if validTOTP(code, k.Secret(), now.Add(3*time.Minute)) {
		t.Fatal("code 3 minutes old accepted")
	}
}

func TestRecoveryCodeFormat(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		c, err := NewRecoveryCode()
		if err != nil || len(c) != 9 || c[4] != '-' {
			t.Fatalf("bad code %q %v", c, err)
		}
		if strings.ContainsAny(c, "01IO") {
			t.Fatalf("ambiguous character in %q", c)
		}
		seen[c] = true
	}
	if len(seen) < 49 {
		t.Fatal("recovery codes repeat")
	}
	if normalizeRecovery(" 8f3k-2q9d ") != "8F3K-2Q9D" {
		t.Fatal("normalize")
	}
}
