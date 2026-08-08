package auth

import (
	"net/http/httptest"
	"testing"
	"time"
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
