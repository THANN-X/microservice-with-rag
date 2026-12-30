package repository

// เทสต์กับ Postgres จริง: การต่อคิวระหว่าง "เจ้าของยืนยันตัว" กับ "คนเก่ากำลัง login" เป็นเรื่องของ row lock ใช้ตัวปลอมพิสูจน์ไม่ได้
//
// รัน: ตั้ง AUTH_SERVICE_TEST_DSN ให้ชี้ auth_db แล้ว go test ./...

import (
	"context"
	"database"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"auth_service/internal/adapter/repository/postgres/entity"
	"auth_service/internal/core/domain"
	port "auth_service/internal/core/port/repo"

	"gorm.io/gorm"
)

func ownerTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AUTH_SERVICE_TEST_DSN")
	if dsn == "" {
		t.Skip("AUTH_SERVICE_TEST_DSN not set")
	}
	db, err := database.ConnectPostgres(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := db.AutoMigrate(&entity.UserEntity{}, &entity.SessionEntity{}, &entity.AdminEntity{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// hash ในเทสต์เป็นข้อความธรรมดา เพราะ repo เทียบแค่ว่าตรงกันไหม ไม่ได้ตรวจ bcrypt
func squattedUser(t *testing.T, db *gorm.DB, users port.UserRepository) *domain.User {
	t.Helper()
	user := &domain.User{FirstName: "Bad", LastName: "Guy", Email: fmt.Sprintf("c-%d@example.com", time.Now().UnixNano()), Password: domain.NewPassword("old-hash")}
	if err := users.CreateUser(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Unscoped().Delete(&entity.SessionEntity{}, "user_id = ?", user.ID)
		db.Unscoped().Delete(&entity.UserEntity{}, user.ID)
	})
	return user
}

func passwordSession(userID uint, token string) *domain.Session {
	return &domain.Session{UserID: &userID, RefreshToken: token, IPAddress: "127.0.0.1", ExpiredAt: time.Now().Add(time.Hour)}
}

func liveSessions(t *testing.T, db *gorm.DB, userID uint) (n int64) {
	t.Helper()
	if err := db.Model(&entity.SessionEntity{}).Where("user_id = ? AND is_revoked = ?", userID, false).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestConfirmEmailOwner_LocksOutEveryoneElse(t *testing.T) {
	db := ownerTestDB(t)
	users, sessions, ctx := NewUserRepository(db), NewSessionRepository(db), context.Background()
	user := squattedUser(t, db, users)
	token := user.Email
	if err := sessions.CreatePasswordSession(ctx, passwordSession(user.ID, token+"-1"), "old-hash"); err != nil {
		t.Fatalf("login before the owner shows up: %v", err)
	}
	stale := *user // แถวที่คำขอแก้โปรไฟล์อ่านไปก่อนเจ้าของยืนยัน

	if ok, err := users.ConfirmEmailOwner(ctx, user.ID, "owner-hash"); err != nil || !ok {
		t.Fatalf("ConfirmEmailOwner = %v, %v, want true", ok, err)
	}
	if n := liveSessions(t, db, user.ID); n != 0 {
		t.Errorf("%d old sessions still work, want 0", n)
	}

	// ทุกทางที่ถือรหัสเก่าอยู่ต้องไม่ได้อะไรกลับไป
	if err := sessions.CreatePasswordSession(ctx, passwordSession(user.ID, token+"-2"), "old-hash"); !errors.Is(err, domain.ErrCredentialsChanged) {
		t.Errorf("login with the old password: %v, want ErrCredentialsChanged", err)
	}
	if err := users.ReplacePassword(ctx, user.ID, "old-hash", "bad-hash"); !errors.Is(err, domain.ErrCredentialsChanged) {
		t.Errorf("change password from the old one: %v, want ErrCredentialsChanged", err)
	}
	stale.FirstName = "Still Bad"
	if err := users.UpdateProfile(ctx, &stale); err != nil {
		t.Fatal(err)
	}
	if ok, err := users.ConfirmEmailOwner(ctx, user.ID, "second-hash"); err != nil || ok {
		t.Errorf("second ConfirmEmailOwner = %v, %v, want false", ok, err)
	}

	got, err := users.FindByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Password.String() != "owner-hash" || !got.EmailVerified {
		t.Errorf("password %q, verified %v, want owner-hash and true", got.Password.String(), got.EmailVerified)
	}
}

// คนเก่ายิง login รัวๆ พร้อมกับที่เจ้าของยืนยันตัว ใครได้ก่อนก็ตาม ต้องไม่เหลือ session ของคนเก่า
func TestConfirmEmailOwner_ConcurrentPasswordLoginLeavesNoSession(t *testing.T) {
	db := ownerTestDB(t)
	users, sessions, ctx := NewUserRepository(db), NewSessionRepository(db), context.Background()

	for round := range 30 {
		user := squattedUser(t, db, users)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				err := sessions.CreatePasswordSession(ctx, passwordSession(user.ID, fmt.Sprintf("%s-%d", user.Email, i)), "old-hash")
				if err != nil && !errors.Is(err, domain.ErrCredentialsChanged) {
					t.Errorf("login: %v", err)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if ok, err := users.ConfirmEmailOwner(ctx, user.ID, "owner-hash"); err != nil || !ok {
				t.Errorf("ConfirmEmailOwner = %v, %v", ok, err)
			}
		}()
		close(start)
		wg.Wait()
		if n := liveSessions(t, db, user.ID); n != 0 {
			t.Fatalf("round %d: %d sessions of the old password survived", round, n)
		}
	}
}
