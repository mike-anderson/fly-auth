package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type Session struct {
	AccessToken string    `json:"access_token"`
	Email       string    `json:"email"`
	UserID      string    `json:"user_id"`
	UserName    string    `json:"user_name"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func EncodeSession(session Session, secret string) (string, error) {
	payload, err := json.Marshal(session)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	sig := sign(body, secret)
	return body + "." + sig, nil
}

func DecodeSession(value, secret string) (Session, error) {
	var session Session
	parts := strings.Split(value, ".")
	if len(parts) != 2 {
		return session, errors.New("invalid session format")
	}
	if !hmac.Equal([]byte(parts[1]), []byte(sign(parts[0], secret))) {
		return session, errors.New("invalid session signature")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return session, err
	}
	if err := json.Unmarshal(payload, &session); err != nil {
		return session, err
	}
	return session, nil
}

func sign(value, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
