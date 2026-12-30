package domain

import (
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// cost ต่างกัน = เวลาต่างกัน → จับเวลาแยกได้ว่าบัญชีไหนมีอยู่จริง
func TestMissingAccountHash_CostsTheSameAsRealPassword(t *testing.T) {
	var p Password
	if err := p.GeneratePassword("some-password"); err != nil {
		t.Fatal(err)
	}
	realCost, err := bcrypt.Cost([]byte(p.String()))
	if err != nil {
		t.Fatal(err)
	}
	missingCost, err := bcrypt.Cost([]byte(missingAccountHash))
	if err != nil {
		t.Fatalf("missingAccountHash is not a valid bcrypt hash: %v", err)
	}
	if missingCost != realCost {
		t.Errorf("missingAccountHash cost = %d, real passwords use %d", missingCost, realCost)
	}
}
