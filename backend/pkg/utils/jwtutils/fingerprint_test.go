package jwtutils

import (
	"strings"
	"testing"
)

func TestSecretFingerprint(t *testing.T) {
	fp := func(secret string) string {
		return NewJWTService(secret, "ecommerce_app").SecretFingerprint()
	}

	// ค่าคาดหวังคำนวณแยกด้วย `printf '%s' ... | sha256sum | cut -c1-8`
	// → ล็อกว่า auth-service กับ bff ได้ค่าที่คนเทียบด้วยมือจากเครื่องมืออื่นได้เหมือนกัน
	if got := fp("Zq8mP2vL9xK4-example"); got != "c3b9fbc2" {
		t.Errorf("fingerprint = %q, want %q", got, "c3b9fbc2")
	}

	if fp("same-secret") != fp("same-secret") {
		t.Error("same secret must give the same fingerprint")
	}

	// ต่างกันแค่ตัวเดียวก็ต้องได้ fingerprint ต่างกัน ไม่งั้นเทียบไม่ได้ว่า secret ตรงกันจริง
	if fp("Zq8mP2vL9xK4-example") == fp("Zq8mP2vL9xK5-example") {
		t.Error("secrets that differ by one character must give different fingerprints")
	}

	secret := "abcdefgh-secret"
	if got := fp(secret); len(got) != 8 || strings.Contains(secret, got) {
		t.Errorf("fingerprint %q must be 8 hex chars and must not reveal the secret", got)
	}
}
