package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
)

func TestSessionRoundTrip(t *testing.T) {
	input := Session{
		AccessToken: "token",
		Email:       "user@example.com",
		UserID:      "123",
		UserName:    "User",
		ExpiresAt:   time.Now().UTC().Round(time.Second),
	}

	encoded, err := EncodeSession(input, "secret")
	if err != nil {
		t.Fatalf("EncodeSession() error = %v", err)
	}
	got, err := DecodeSession(encoded, "secret")
	if err != nil {
		t.Fatalf("DecodeSession() error = %v", err)
	}
	if got.Email != input.Email || got.UserID != input.UserID {
		t.Fatalf("decoded session mismatch: %#v", got)
	}
}

func TestExtractBearerTokenRejectsMalformedHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "broken")

	if _, err := ExtractBearerToken(req); err == nil {
		t.Fatal("expected malformed authorization error")
	}
}

func TestJWTVerifierValidatesSignatureAndClaims(t *testing.T) {
	verifier, privateKey := testVerifier(t)
	token := signedToken(t, privateKey, jwt.RegisteredClaims{
		Subject:   "user-123",
		Issuer:    "https://auth.example.com",
		Audience:  jwt.ClaimStrings{"https://auth.example.com"},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	})

	claims, err := verifier.VerifyAccessToken(t.Context(), token)
	if err != nil {
		t.Fatalf("VerifyAccessToken() error = %v", err)
	}
	if claims.Email != "user@example.com" || claims.Subject != "user-123" {
		t.Fatalf("unexpected claims: %#v", claims)
	}
}

func TestJWTVerifierRejectsInvalidTokens(t *testing.T) {
	verifier, privateKey := testVerifier(t)
	tests := []struct {
		name   string
		claims jwt.RegisteredClaims
	}{
		{
			name: "issuer",
			claims: jwt.RegisteredClaims{
				Subject: "user-123", Issuer: "https://evil.example.com",
				Audience:  jwt.ClaimStrings{"https://auth.example.com"},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			},
		},
		{
			name: "audience",
			claims: jwt.RegisteredClaims{
				Subject: "user-123", Issuer: "https://auth.example.com",
				Audience:  jwt.ClaimStrings{"https://evil.example.com"},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			},
		},
		{
			name: "expired",
			claims: jwt.RegisteredClaims{
				Subject: "user-123", Issuer: "https://auth.example.com",
				Audience:  jwt.ClaimStrings{"https://auth.example.com"},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			},
		},
		{
			name: "missing expiration",
			claims: jwt.RegisteredClaims{
				Subject: "user-123", Issuer: "https://auth.example.com",
				Audience: jwt.ClaimStrings{"https://auth.example.com"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token := signedToken(t, privateKey, tt.claims)
			if _, err := verifier.VerifyAccessToken(t.Context(), token); err == nil {
				t.Fatal("expected verification error")
			}
		})
	}
}

func TestJWTVerifierRejectsInvalidSignatureAndAlgorithm(t *testing.T) {
	verifier, privateKey := testVerifier(t)
	claims := jwt.RegisteredClaims{
		Subject: "user-123", Issuer: "https://auth.example.com",
		Audience:  jwt.ClaimStrings{"https://auth.example.com"},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}
	token := signedToken(t, privateKey, claims)
	token = token[:len(token)-1] + "x"
	if _, err := verifier.VerifyAccessToken(t.Context(), token); err == nil {
		t.Fatal("expected signature verification error")
	}

	hmacToken := jwt.NewWithClaims(jwt.SigningMethodHS256, &Claims{
		Email: "user@example.com", EmailVerified: true, RegisteredClaims: claims,
	})
	hmacToken.Header["kid"] = "test"
	raw, err := hmacToken.SignedString([]byte("secret"))
	if err != nil {
		t.Fatalf("SignedString() error = %v", err)
	}
	if _, err := verifier.VerifyAccessToken(t.Context(), raw); err == nil {
		t.Fatal("expected algorithm verification error")
	}
}

func TestJWTVerifierRejectsUnverifiedEmail(t *testing.T) {
	verifier, privateKey := testVerifier(t)
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, &Claims{
		Email: "user@example.com",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "user-123",
			Issuer:    "https://auth.example.com",
			Audience:  jwt.ClaimStrings{"https://auth.example.com"},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	})
	token.Header["kid"] = "test"
	raw, err := token.SignedString(privateKey)
	if err != nil {
		t.Fatalf("SignedString() error = %v", err)
	}
	if _, err := verifier.VerifyAccessToken(t.Context(), raw); err == nil {
		t.Fatal("expected unverified email error")
	}
}

func testVerifier(t *testing.T) (*JWTVerifier, ed25519.PrivateKey) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}
	jwks, err := json.Marshal(map[string]any{
		"keys": []map[string]string{{
			"kty": "OKP",
			"crv": "Ed25519",
			"x":   base64.RawURLEncoding.EncodeToString(publicKey),
			"kid": "test",
			"alg": "EdDSA",
			"use": "sig",
		}},
	})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	keys, err := keyfunc.NewJWKSetJSON(jwks)
	if err != nil {
		t.Fatalf("NewJWKSetJSON() error = %v", err)
	}
	base, _ := url.Parse("https://auth.example.com/neondb/auth")
	verifier, err := NewJWTVerifierWithKeyfunc(base, keys)
	if err != nil {
		t.Fatalf("NewJWTVerifierWithKeyfunc() error = %v", err)
	}
	return verifier, privateKey
}

func signedToken(t *testing.T, privateKey ed25519.PrivateKey, registered jwt.RegisteredClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, &Claims{
		Email:            "user@example.com",
		EmailVerified:    true,
		Name:             "User",
		RegisteredClaims: registered,
	})
	token.Header["kid"] = "test"
	raw, err := token.SignedString(privateKey)
	if err != nil {
		t.Fatalf("SignedString() error = %v", err)
	}
	return raw
}
