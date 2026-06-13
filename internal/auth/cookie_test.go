package auth_test

import (
	"net/http/httptest"
	"testing"
	"waffle-app/internal/auth"
)

func TestSetCookieWithConfigAppliesSecurityOptions(t *testing.T) {
	rr := httptest.NewRecorder()

	auth.SetCookieWithConfig(rr, "token-123", auth.CookieConfig{
		Secure: true,
		MaxAge: 3600,
	})

	cookies := rr.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	cookie := cookies[0]
	if !cookie.HttpOnly {
		t.Fatal("expected HttpOnly cookie")
	}
	if !cookie.Secure {
		t.Fatal("expected Secure cookie")
	}
	if cookie.MaxAge != 3600 {
		t.Fatalf("expected MaxAge 3600, got %d", cookie.MaxAge)
	}
}

func TestClearCookieExpiresSession(t *testing.T) {
	rr := httptest.NewRecorder()

	auth.ClearCookieWithConfig(rr, auth.CookieConfig{Secure: true})

	cookies := rr.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Value != "" {
		t.Fatalf("expected empty cookie value, got %q", cookie.Value)
	}
	if cookie.MaxAge != -1 {
		t.Fatalf("expected MaxAge -1, got %d", cookie.MaxAge)
	}
	if !cookie.Secure {
		t.Fatal("expected Secure cookie")
	}
}
