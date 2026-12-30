package repository

import (
	"context"
	"errors"

	"auth_service/internal/adapter/repository/postgres/entity"
	"auth_service/internal/core/domain"
	port "auth_service/internal/core/port/repo"

	"gorm.io/gorm"
)

// What: userRepositoryDB คือ Postgres implementation ของ UserRepository interface
// Why:  แยก DB logic ออกจาก domain/service ทำให้เรียกใช้ผ่าน interface และเปลี่ยน DB ได้โดยไม่กระทบโค้ด business
type userRepositoryDB struct {
	db *gorm.DB
}

// What: constructor — return เป็น interface เพื่อ enforce Dependency Inversion
func NewUserRepository(db *gorm.DB) port.UserRepository {
	return &userRepositoryDB{db: db}
}

// What: บันทึก user ใหม่ลง DB แล้ว sync ID กลับไปยัง domain object
// Why:  domain object ต้องรู้ ID ที่ DB generate ไว้เพื่อใช้ในการ create session ต่อไป
func (r *userRepositoryDB) CreateUser(ctx context.Context, user *domain.User) error {
	// What: แปลง domain model → GORM entity ก่อนบันทึก — domain ต้องไม่รู้จัก ORM
	userEntity := entity.ToUserEntity(user)

	if result := r.db.WithContext(ctx).Create(userEntity); result.Error != nil {
		// email มี unique index → safety net เผื่อ race กับการเช็คซ้ำใน service layer
		return toDomainDBError(result.Error)
	}
	// What: sync ค่าที่ DB generate กลับไปยัง domain object
	user.ID = userEntity.ID
	user.CreatedAt = userEntity.CreatedAt
	user.UpdatedAt = userEntity.UpdatedAt
	// Why: Role มาจาก `default:'customer'` ใน entity tag — GORM เติมค่าให้ตอน insert
	//      ต้อง sync กลับ ไม่งั้น response ของ RegisterUser คืน role เป็น empty string
	user.Role = userEntity.Role

	return nil
}

// What: แก้เฉพาะช่องโปรไฟล์
// Why ไม่ Save ทั้งแถว? แถวที่อ่านมาก่อนหน้านี้มีรหัสผ่านเก่าติดมาด้วย
//
//	ถ้าเจ้าของอีเมลเพิ่งยืนยันตัวระหว่างนั้น การเขียนทั้งแถวจะเอารหัสเก่ากลับมา
func (r *userRepositoryDB) UpdateProfile(ctx context.Context, user *domain.User) error {
	return r.db.WithContext(ctx).Model(&entity.UserEntity{}).
		Where("id = ?", user.ID).
		Updates(map[string]any{
			"first_name": user.FirstName,
			"last_name":  user.LastName,
			"phone":      user.Phone,
			"address":    user.Address,
		}).Error
}

// What: เปลี่ยนรหัสผ่านแบบเทียบก่อนเขียน (compare-and-set)
func (r *userRepositoryDB) ReplacePassword(ctx context.Context, userID uint, oldHash, newHash string) error {
	result := r.db.WithContext(ctx).Model(&entity.UserEntity{}).
		Where("id = ? AND password = ?", userID, oldHash).
		Update("password", newHash)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return domain.ErrCredentialsChanged
	}
	return nil
}

// What: ยกบัญชีให้เจ้าของอีเมลตัวจริง ดู GoogleLoginUser
//
// Why ต้อง UPDATE user ก่อน session? UPDATE ล็อกแถว user ไว้จนจบ transaction
//
//	คนที่กำลัง login ด้วยรหัสเก่า (CreatePasswordSession) จะเสร็จก่อนเรา แล้วโดนยกเลิกข้างล่าง
//	หรือไม่ก็ต้องรอเรา แล้วพบว่ารหัสเปลี่ยนไปแล้ว → ไม่มี session ไหนหลุดรอด
func (r *userRepositoryDB) ConfirmEmailOwner(ctx context.Context, userID uint, newHash string) (bool, error) {
	confirmed := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&entity.UserEntity{}).
			Where("id = ? AND email_verified = ?", userID, false).
			Updates(map[string]any{"password": newHash, "email_verified": true})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return nil // กด Google พร้อมกันสองครั้ง อีกคำขอทำไปแล้ว
		}
		confirmed = true
		return tx.Model(&entity.SessionEntity{}).
			Where("user_id = ? AND is_revoked = ?", userID, false).
			Update("is_revoked", true).Error
	})
	return confirmed && err == nil, err
}

// What: soft-delete user (GORM เติม deleted_at แทนลบจริง)
func (r *userRepositoryDB) DeleteUser(ctx context.Context, id uint) error {
	userEntity := &entity.UserEntity{}
	result := r.db.WithContext(ctx).Delete(userEntity, id)
	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected == 0 {
		return result.Error
	}

	return nil
}

// What: ค้นหา user ด้วย primary key
// Why:  ใช้ First() แทน Find() เพราะเราต้องการ exactly 1 record และให้ ErrRecordNotFound ถ้าไม่เจอ
func (r *userRepositoryDB) FindByID(ctx context.Context, id uint) (*domain.User, error) {
	userEntity := &entity.UserEntity{}
	result := r.db.WithContext(ctx).First(userEntity, id)
	if result.Error != nil {
		// What: แปลง GORM not-found error → domain error เพื่อ decouple DB จาก service
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, domain.ErrUserNotFound
		}
		return nil, result.Error
	}
	return userEntity.ToUserDomain(), nil
}

// What: ค้นหา user ด้วย email (ใช้ตอน login และตรวจ email ซ้ำ)
func (r *userRepositoryDB) FindByEmail(ctx context.Context, email string) (*domain.User, error) {
	userEntity := &entity.UserEntity{}
	result := r.db.WithContext(ctx).First(userEntity, "email = ?", email)
	if result.Error != nil {
		// What: คืน domain.ErrUserNotFound เพื่อให้ service ใช้ errors.Is() ได้ตรง
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, domain.ErrUserNotFound
		}
		return nil, result.Error
	}

	return userEntity.ToUserDomain(), nil
}
