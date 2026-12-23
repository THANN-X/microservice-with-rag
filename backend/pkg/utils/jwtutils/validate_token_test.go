package jwtutils

import (
	"testing"
	"time"
)

// token ที่แกะไม่ออกเลย (ไม่มีจุด) ทำให้ jwt คืน token เป็น nil — เคยทำให้ ValidateToken panic
// และ BFF ดับทั้งตัวจาก request เดียวที่ไม่ต้อง login
func TestValidateToken_BadTokenReturnsErrorWithoutPanic(t *testing.T) {
	svc := NewJWTService("test-secret", "test")

	valid, err := svc.GenerateToken(1, "user", AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := NewJWTService("other-secret", "test").GenerateToken(1, "admin", AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	expiredSvc := NewJWTService("test-secret", "test")
	expiredSvc.AccessExpiry = -time.Minute
	expired, err := expiredSvc.GenerateToken(1, "user", AccessToken)
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		"empty":             "",
		"no dots":           "abc",
		"two parts":         "abc.def",
		"garbage parts":     "a.b.c",
		"broken signature":  valid + "x",
		"signed by another": otherKey,
		"expired":           expired,
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			claims, err := svc.ValidateToken(token)
			if err == nil {
				t.Error("err = nil, want an error")
			}
			if claims != nil {
				t.Errorf("claims = %+v, want nil", claims)
			}
		})
	}
}

func TestValidateToken_ValidTokenReturnsClaims(t *testing.T) {
	svc := NewJWTService("test-secret", "test")
	token, err := svc.GenerateToken(7, "admin", RefreshToken)
	if err != nil {
		t.Fatal(err)
	}

	claims, err := svc.ValidateToken(token)
	if err != nil {
		t.Fatalf("ValidateToken: %v", err)
	}
	if claims.UserID != 7 || claims.Role != "admin" || claims.Type != RefreshToken {
		t.Errorf("claims = %+v, want user 7 / admin / refresh", claims)
	}
}
