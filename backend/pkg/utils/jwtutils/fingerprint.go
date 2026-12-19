package jwtutils

import (
	"crypto/sha256"
	"encoding/hex"
)

// SecretFingerprint คืน 8 ตัวอักษรแรกของ SHA-256(SecretKey) สำหรับ log ตอน start
//
// WHY ไม่ log secret ตรงๆ?
//   - log ถูกอ่าน ถูก copy ไปถามคนอื่น และถูกเก็บนานกว่า .env มาก
//   - แต่ auth-service กับ bff ต้องใช้ secret ตัวเดียวกัน ถ้าไม่ตรง login ผ่านแต่ทุก API ได้ 401
//     → fingerprint ให้เทียบจาก log ได้ว่าตรงกันไหม โดยไม่เปิดเผยตัว secret
//
// WHY ใช้ได้อย่างปลอดภัย?
//   - hash ย้อนกลับเป็น secret ไม่ได้ และเอาไปเซ็น token ไม่ได้
//   - แต่ถ้า secret อ่อน (เช่น "password") คนร้ายลอง hash คำที่น่าจะเป็นแล้วเทียบได้
//     → ปลอดภัยเฉพาะ secret ที่สุ่มมาจริง เช่น `openssl rand -hex 32`
func (j *JWTService) SecretFingerprint() string {
	sum := sha256.Sum256([]byte(j.SecretKey))
	return hex.EncodeToString(sum[:4])
}
