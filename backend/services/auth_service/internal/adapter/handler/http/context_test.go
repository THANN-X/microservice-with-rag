package http

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	service "auth_service/internal/core/port/service"
	dto "auth_service/internal/core/port/service/dto"

	"github.com/gofiber/fiber/v2"
)

// ctxKey ใช้แปะค่าลง context เพื่อเช็คว่า service ได้ context "ตัวเดียวกับ" ที่ middleware ตั้งไว้
type ctxKey struct{}

// fakeAuthService / fakeAdminService เก็บ context ที่ handler ส่งเข้ามาไว้ตรวจ
// method ที่ไม่ได้ override จะ panic (embed interface เป็น nil) → ถ้า handler เรียกผิดตัว test พังทันที
type fakeAuthService struct {
	service.AuthService
	got context.Context
}

func (f *fakeAuthService) LoginUser(ctx context.Context, _, _, _, _ string) (*dto.LoginResponse, error) {
	f.got = ctx
	return nil, ctx.Err()
}

func (f *fakeAuthService) LoginAdmin(ctx context.Context, _, _, _, _ string) (*dto.LoginResponse, error) {
	f.got = ctx
	return nil, ctx.Err()
}

type fakeAdminService struct {
	service.AdminService
	got context.Context
}

func (f *fakeAdminService) RegisterAdmin(ctx context.Context, _ *dto.CreateAdminRequest, _ string) (*dto.AdminResponse, error) {
	f.got = ctx
	return nil, ctx.Err()
}

// TestHandlers_PassRequestContextToService ตรวจว่า handler ส่ง c.UserContext() ให้ service
// ไม่ใช่ c.Context() (*fasthttp.RequestCtx) ซึ่ง Err() เป็น nil เสมอจนกว่า server จะ shutdown
// และถูก recycle ไปใช้กับ request ถัดไปหลัง handler return
func TestHandlers_PassRequestContextToService(t *testing.T) {
	authSvc := &fakeAuthService{}
	adminSvc := &fakeAdminService{}
	authH := NewAuthHandler(nil, adminSvc, authSvc, true)
	adminH := NewAdminHandler(adminSvc)

	tests := []struct {
		name string
		path string
		body string
		h    fiber.Handler
		got  func() context.Context
	}{
		{"LoginUser", "/auth/user-login", `{"email":"a@b.co","password":"password123"}`, authH.LoginUser, func() context.Context { return authSvc.got }},
		{"LoginAdmin", "/auth/admin-login", `{"username":"root","password":"password123"}`, authH.LoginAdmin, func() context.Context { return authSvc.got }},
		{"RegisterAdmin", "/admins/register", `{"username":"root","password":"password123"}`, adminH.RegisterAdmin, func() context.Context { return adminSvc.got }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// จำลอง middleware ที่ตั้ง request context (เช่น deadline / tracing) แล้ว cancel ไปแล้ว
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "req-123"))
			cancel()

			app := fiber.New()
			app.Post(tt.path, func(c *fiber.Ctx) error {
				c.SetUserContext(ctx)
				return c.Next()
			}, tt.h)

			req := httptest.NewRequest("POST", tt.path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("POST %s: %v", tt.path, err)
			}
			resp.Body.Close()

			got := tt.got()
			if got == nil {
				t.Fatal("service was not called")
			}
			if !errors.Is(got.Err(), context.Canceled) {
				t.Errorf("service ctx.Err() = %v, want context.Canceled (handler did not pass c.UserContext())", got.Err())
			}
			if v := got.Value(ctxKey{}); v != "req-123" {
				t.Errorf("service ctx value = %v, want req-123", v)
			}
		})
	}
}
