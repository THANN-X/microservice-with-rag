package port

import (
	"auth_service/internal/core/domain"
	"context"
)

// What: UserRepository คือ interface สำหรับเข้าถึงข้อมูล user ใน persistence layer
// Why:  domain/service ต้อง depend บน interface ไม่ใช่ concrete struct
//       (ทำให้ test ด้วย mock repo ได้โดยไม่ต้องใช้ DB จริง)
// TODO: เพิ่ม FindByEmail หรือ pagination method ถ้า admin ต้องการดูรายชื่อ user ทั้งหมด
type UserRepository interface {

	// Modification
	CreateUser(ctx context.Context, user *domain.User) error
	// What: แก้เฉพาะชื่อ เบอร์ ที่อยู่ ไม่แตะรหัสผ่าน
	UpdateProfile(ctx context.Context, user *domain.User) error
	// What: เปลี่ยนรหัส เฉพาะเมื่อ hash ใน DB ยังเป็น oldHash ไม่งั้นคืน ErrCredentialsChanged
	ReplacePassword(ctx context.Context, userID uint, oldHash, newHash string) error
	// What: เจ้าของอีเมลยืนยันตัวครั้งแรก → เปลี่ยนรหัสเดิมเป็น newHash และยกเลิกทุก session
	// Returns: false = มีคนยืนยันไปก่อนแล้ว ไม่ได้แก้อะไร
	ConfirmEmailOwner(ctx context.Context, userID uint, newHash string) (bool, error)
	DeleteUser(ctx context.Context, id uint) error

	// Retrieval
	FindByID(ctx context.Context, id uint) (*domain.User, error)
	FindByEmail(ctx context.Context, email string) (*domain.User, error)
}
