package auth

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Audience for the CEO admin. The shop (aud=shop) gets its own audience in wave 7.
const AudienceAdmin = "cao-admin"

type Claims struct {
	TokenVersion int   `json:"tv"`
	AuthTime     int64 `json:"auth_time"`
	MFA          bool  `json:"mfa"`
	jwt.RegisteredClaims
}

type Signer struct {
	Secret []byte
	Issuer string
	TTL    time.Duration
}

func (s Signer) Issue(userID uuid.UUID, tv int, authTime time.Time, mfa bool, now time.Time) (string, Claims, error) {
	c := Claims{
		TokenVersion: tv,
		AuthTime:     authTime.Unix(),
		MFA:          mfa,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.Issuer,
			Audience:  jwt.ClaimStrings{AudienceAdmin},
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(s.TTL)),
			ID:        uuid.NewString(),
		},
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(s.Secret)
	return tok, c, err
}

var ErrExpired = errors.New("token expired")

// Parse pins HS256, checks iss/aud/exp/nbf with 60 s leeway (auth-flow §1.2, §6).
func (s Signer) Parse(raw string) (*Claims, error) {
	c := &Claims{}
	_, err := jwt.ParseWithClaims(raw, c, func(*jwt.Token) (any, error) { return s.Secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(s.Issuer),
		jwt.WithAudience(AudienceAdmin),
		jwt.WithLeeway(60*time.Second),
		jwt.WithExpirationRequired(),
	)
	if errors.Is(err, jwt.ErrTokenExpired) {
		return nil, ErrExpired
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}
