package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("secret-2026")
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !VerifyPassword("secret-2026", hash) {
		t.Fatal("expected VerifyPassword to succeed")
	}
	if VerifyPassword("wrong", hash) {
		t.Fatal("expected VerifyPassword to reject wrong password")
	}
	if _, err := HashPassword("123"); err == nil {
		t.Fatal("expected weak PIN error for <4 chars")
	}
}

func TestTokenSignAndVerify(t *testing.T) {
	mgr := NewManager("test-secret-32-bytes-minimum-key")
	now := time.Now()
	tok, err := mgr.SignAdminToken(now)
	if err != nil {
		t.Fatalf("SignAdminToken failed: %v", err)
	}
	if !mgr.VerifyAdminToken(tok, now.Add(time.Hour)) {
		t.Fatal("expected token to verify within validity window")
	}
	if mgr.VerifyAdminToken(tok, now.Add(SessionDuration+time.Minute)) {
		t.Fatal("expected expired token to fail verification")
	}
	if mgr.VerifyAdminToken(tok+"x", now) {
		t.Fatal("expected tampered token to fail verification")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	if !mgr.IsAdminRequest(req) {
		t.Fatal("expected IsAdminRequest to return true for valid cookie")
	}
}
