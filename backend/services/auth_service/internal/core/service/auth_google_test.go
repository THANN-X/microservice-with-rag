package service

import (
	"auth_service/internal/core/domain"
	repo "auth_service/internal/core/port/repo"
	"context"
	"jwtutils"
	"testing"

	"google.golang.org/api/idtoken"
)

// memoryUsers เก็บ user คนเดียว พอสำหรับเดินตาม GoogleLoginUser (การล็อกและ session ดูเทสต์กับ Postgres จริง)
type memoryUsers struct {
	repo.UserRepository
	user      *domain.User
	confirmed int
}

func (m *memoryUsers) FindByEmail(_ context.Context, email string) (*domain.User, error) {
	if m.user == nil || m.user.Email != email {
		return nil, domain.ErrUserNotFound
	}
	found := *m.user
	return &found, nil
}

func (m *memoryUsers) CreateUser(_ context.Context, user *domain.User) error {
	user.ID, user.Role = 1, "customer"
	saved := *user
	m.user = &saved
	return nil
}

func (m *memoryUsers) ConfirmEmailOwner(_ context.Context, _ uint, newHash string) (bool, error) {
	m.confirmed++
	m.user.Password, m.user.EmailVerified = domain.NewPassword(newHash), true
	return true, nil
}

type memorySessions struct{ repo.SessionRepository }

func (memorySessions) CreateSession(context.Context, *domain.Session) error { return nil }

func googleService(users *memoryUsers, email string) *authService {
	svc := NewAuthService(users, nil, memorySessions{}, jwtutils.NewJWTService("test-secret", "test"), "shop").(*authService)
	svc.validateGoogle = func(context.Context, string, string) (*idtoken.Payload, error) {
		return &idtoken.Payload{Claims: map[string]any{"email": email, "email_verified": true, "given_name": "Cee"}}, nil
	}
	return svc
}

// คนอื่นสมัครด้วยอีเมลของ C ไว้ก่อน พอ C ตัวจริงเข้าผ่าน Google รหัสที่คนนั้นตั้งไว้ต้องใช้ไม่ได้อีก
func TestGoogleLogin_FirstTimeDropsPasswordSetBySomeoneElse(t *testing.T) {
	squatted := &domain.User{ID: 3, Email: "c@example.com", Role: "customer"}
	if err := squatted.SetPassword("badguy999"); err != nil {
		t.Fatal(err)
	}
	users := &memoryUsers{user: squatted}
	svc := googleService(users, "c@example.com")

	first, err := svc.GoogleLoginUser(context.Background(), "token", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !first.PasswordReset {
		t.Error("first Google login: PasswordReset = false, want true so the shop can tell the customer")
	}
	if users.user.CheckPassword("badguy999") == nil {
		t.Error("the password set before the owner confirmed still works")
	}

	// ครั้งต่อไปต้องไม่ยกเลิกอะไรอีก ไม่งั้นเครื่องอื่นของ C จะหลุดทุกครั้งที่กด Google
	second, err := svc.GoogleLoginUser(context.Background(), "token", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if second.PasswordReset || users.confirmed != 1 {
		t.Errorf("second Google login: PasswordReset = %v, confirmed %d times, want false and 1", second.PasswordReset, users.confirmed)
	}
}

func TestGoogleLogin_NewAccountStartsConfirmed(t *testing.T) {
	users := &memoryUsers{}
	res, err := googleService(users, "new@example.com").GoogleLoginUser(context.Background(), "token", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !users.user.EmailVerified || res.PasswordReset || users.confirmed != 0 {
		t.Errorf("EmailVerified = %v, PasswordReset = %v, confirmed %d times, want true, false, 0",
			users.user.EmailVerified, res.PasswordReset, users.confirmed)
	}
}
