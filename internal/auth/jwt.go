package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
)

type Claims struct {
	Email         string `json:"email"`
	EmailVerified bool   `json:"emailVerified"`
	Name          string `json:"name"`
	jwt.RegisteredClaims
}

type Verifier interface {
	VerifyAccessToken(ctx context.Context, token string) (*Claims, error)
}

// VerifierFunc adapts a plain function to Verifier.
type VerifierFunc func(ctx context.Context, token string) (*Claims, error)

func (f VerifierFunc) VerifyAccessToken(ctx context.Context, token string) (*Claims, error) {
	return f(ctx, token)
}

type JWTVerifier struct {
	keys     keyfunc.Keyfunc
	issuer   string
	audience string
}

func NewJWTVerifier(authBaseURL, jwksURL *url.URL) (*JWTVerifier, error) {
	keys, err := keyfunc.NewDefault([]string{jwksURL.String()})
	if err != nil {
		return nil, fmt.Errorf("initialize JWKS verifier: %w", err)
	}
	return NewJWTVerifierWithKeyfunc(authBaseURL, keys)
}

func NewJWTVerifierWithKeyfunc(authBaseURL *url.URL, keys keyfunc.Keyfunc) (*JWTVerifier, error) {
	if authBaseURL == nil || authBaseURL.Scheme == "" || authBaseURL.Host == "" {
		return nil, errors.New("auth base URL must be absolute")
	}
	if keys == nil {
		return nil, errors.New("JWKS keyfunc is required")
	}
	origin := authBaseURL.Scheme + "://" + authBaseURL.Host
	return &JWTVerifier{keys: keys, issuer: origin, audience: origin}, nil
}

func (v *JWTVerifier) VerifyAccessToken(ctx context.Context, token string) (*Claims, error) {
	if v == nil || v.keys == nil {
		return nil, errors.New("JWT verifier is not initialized")
	}
	claims := &Claims{}
	parsed, err := jwt.ParseWithClaims(token, claims, v.keys.KeyfuncCtx(ctx),
		jwt.WithValidMethods([]string{jwt.SigningMethodEdDSA.Alg()}),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(v.audience),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return nil, fmt.Errorf("verify access token: %w", err)
	}
	if !parsed.Valid {
		return nil, errors.New("invalid access token")
	}
	if claims.Subject == "" || claims.Email == "" || !claims.EmailVerified {
		return nil, errors.New("missing required verified identity claims")
	}
	return claims, nil
}

func BuildLoginURL(base *url.URL, returnTo string) string {
	u := *base
	u.Path = strings.TrimRight(base.Path, "/") + "/auth/login"
	q := u.Query()
	if returnTo != "" {
		q.Set("return_to", returnTo)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
