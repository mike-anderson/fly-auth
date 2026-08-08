package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

type Claims struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	jwt.RegisteredClaims
}

type Verifier interface {
	VerifyAccessToken(ctx context.Context, token string) (*Claims, error)
}

type JWTVerifier struct{}

func (v *JWTVerifier) VerifyAccessToken(_ context.Context, token string) (*Claims, error) {
	parsed, _, err := new(jwt.Parser).ParseUnverified(token, &Claims{})
	if err != nil {
		return nil, err
	}
	claims, ok := parsed.Claims.(*Claims)
	if !ok {
		return nil, errors.New("invalid claims")
	}
	if claims.Subject == "" || claims.Email == "" {
		return nil, errors.New("missing required claims")
	}
	return claims, nil
}

func BuildLoginURL(base *url.URL, returnTo string) string {
	u := *base
	u.Path = strings.TrimRight(base.Path, "/") + "/sign-in"
	q := u.Query()
	if returnTo != "" {
		q.Set("callbackURL", returnTo)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func ExtractBearerToken(r *http.Request) (string, error) {
	header := r.Header.Get("Authorization")
	if header == "" {
		return "", errors.New("authorization header missing")
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
		return "", fmt.Errorf("invalid authorization header")
	}
	return strings.TrimSpace(parts[1]), nil
}
