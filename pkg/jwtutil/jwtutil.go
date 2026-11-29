package jwtutil

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Token lifetimes.
const (
	AccessTokenTTL  = 45 * time.Minute
	RefreshTokenTTL = 24 * time.Hour
)

// TokenType distinguishes access tokens from refresh tokens.
const (
	TokenTypeAccess  = "access"
	TokenTypeRefresh = "refresh"
)

// Claims is a lightweight JWT claim set. Only the user ID (as Subject)
// is stored in the token; username and roles live in the server's session cache.
type Claims struct {
	jwt.RegisteredClaims
	TokenType string `json:"typ"`
}

// GenerateAccessToken creates a short-lived access JWT containing only the user ID.
func GenerateAccessToken(secret, userID string) (string, error) {
	return generateToken(secret, userID, AccessTokenTTL, TokenTypeAccess)
}

// GenerateRefreshToken creates a long-lived refresh JWT containing only the user ID.
func GenerateRefreshToken(secret, userID string) (string, error) {
	return generateToken(secret, userID, RefreshTokenTTL, TokenTypeRefresh)
}

func generateToken(secret, userID string, ttl time.Duration, tokenType string) (string, error) {
	now := time.Now().UTC()

	// Short random nonce ensures tokens are unique even when generated
	// in the same second (needed for rolling refresh token detection).
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}

	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        hex.EncodeToString(nonce[:]),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
			Issuer:    "landing",
			Subject:   userID,
		},
		TokenType: tokenType,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

// ValidateToken parses and validates a JWT. Returns claims if valid.
// Does NOT check TokenType — use ValidateAccessToken / ValidateRefreshToken for that.
func ValidateToken(secret, tokenStr string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return []byte(secret), nil
	})
	if err != nil {
		return nil, fmt.Errorf("invalid token: %w", err)
	}

	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("invalid token claims")
	}

	return claims, nil
}

// ValidateAccessToken validates a JWT and ensures it is an access token.
func ValidateAccessToken(secret, tokenStr string) (*Claims, error) {
	claims, err := ValidateToken(secret, tokenStr)
	if err != nil {
		return nil, err
	}
	if claims.TokenType != TokenTypeAccess {
		return nil, fmt.Errorf("expected access token, got %q", claims.TokenType)
	}
	return claims, nil
}

// ValidateRefreshToken validates a JWT's signature, expiry, and refresh token type.
func ValidateRefreshToken(secret, tokenStr string) (*Claims, error) {
	claims, err := ValidateToken(secret, tokenStr)
	if err != nil {
		return nil, err
	}
	if claims.TokenType != TokenTypeRefresh {
		return nil, fmt.Errorf("expected refresh token, got %q", claims.TokenType)
	}
	return claims, nil
}
