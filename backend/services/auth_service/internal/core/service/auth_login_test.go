package service

import (
	"auth_service/internal/core/domain"
	repo "auth_service/internal/core/port/repo"
	"context"
	"errs"
	"net/http"
	"testing"
)

type fakeUserRepo struct {
	repo.UserRepository
	user *domain.User
}

func (f fakeUserRepo) FindByEmail(_ context.Context, email string) (*domain.User, error) {
	if f.user.Email != email {
		return nil, domain.ErrUserNotFound
	}
	return f.user, nil
}

type fakeAdminRepo struct {
	repo.AdminRepository
	admin *domain.Admin
}

// repo จริงคืน nil, nil เมื่อไม่เจอ
func (f fakeAdminRepo) FindByUsername(_ context.Context, username string) (*domain.Admin, error) {
	if f.admin.Username != username {
		return nil, nil
	}
	return f.admin, nil
}

// บัญชีไม่มีอยู่กับรหัสผิดต้องแยกจากกันไม่ได้ ไม่งั้นไล่อีเมลดูได้ว่าใครเป็นลูกค้า
func TestLogin_FailureDoesNotRevealWhetherAccountExists(t *testing.T) {
	user := &domain.User{ID: 1, Email: "som@example.com"}
	if err := user.SetPassword("correct-password"); err != nil {
		t.Fatal(err)
	}
	admin := &domain.Admin{ID: 1, Username: "ann"}
	if err := admin.Password.GeneratePassword("correct-password"); err != nil {
		t.Fatal(err)
	}
	svc := NewAuthService(fakeUserRepo{user: user}, fakeAdminRepo{admin: admin}, nil, nil, "")
	ctx := context.Background()

	userLogin := func(id string) error {
		_, err := svc.LoginUser(ctx, id, "wrong-password", "", "")
		return err
	}
	adminLogin := func(id string) error {
		_, err := svc.LoginAdmin(ctx, id, "wrong-password", "", "")
		return err
	}

	for _, tc := range []struct {
		name             string
		login            func(id string) error
		existing, absent string
	}{
		{"user", userLogin, "som@example.com", "nobody@example.com"},
		{"admin", adminLogin, "ann", "nobody"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrongPassword, noAccount := tc.login(tc.existing), tc.login(tc.absent)

			appErr, ok := wrongPassword.(errs.AppError)
			if !ok || appErr.Code != http.StatusUnauthorized {
				t.Fatalf("wrong password: got %v, want a 401 AppError", wrongPassword)
			}
			if noAccount != wrongPassword {
				t.Errorf("no account answers %q but wrong password answers %q, want the same", noAccount, wrongPassword)
			}
		})
	}
}
