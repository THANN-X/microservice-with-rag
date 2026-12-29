package http

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	service "auth_service/internal/core/port/service"
	dto "auth_service/internal/core/port/service/dto"

	"github.com/gofiber/fiber/v2"
)

type loginOKService struct{ service.AuthService }

func (loginOKService) LoginUser(context.Context, string, string, string, string) (*dto.LoginResponse, error) {
	return &dto.LoginResponse{AccessToken: "access", RefreshToken: "refresh"}, nil
}

func (loginOKService) Logout(context.Context, string) error { return nil }

// ทั้งตอนตั้งและตอนลบ cookie ต้องมี Secure ตรงกับ config
// (บน HTTPS browser ไม่ยอมให้ cookie ที่ไม่มี Secure ไปทับ/ลบตัวที่มี → logout แล้ว cookie ค้าง)
func TestRefreshTokenCookie_SecureFollowsConfig(t *testing.T) {
	for _, secure := range []bool{true, false} {
		h := NewAuthHandler(nil, nil, loginOKService{}, secure)
		app := fiber.New()
		app.Post("/login", h.LoginUser)
		app.Post("/logout", h.Logout)

		for path, body := range map[string]string{
			"/login":  `{"email":"a@example.com","password":"password123"}`,
			"/logout": `{}`,
		} {
			req := httptest.NewRequest("POST", path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Cookie", "refresh_token=refresh")
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			cookies := res.Cookies()
			if res.StatusCode != 200 || len(cookies) != 1 {
				t.Fatalf("%s: status=%d cookies=%v, want 200 and one cookie", path, res.StatusCode, cookies)
			}
			if c := cookies[0]; c.Secure != secure || !c.HttpOnly {
				t.Errorf("%s: Secure=%v HttpOnly=%v, want %v and true", path, c.Secure, c.HttpOnly, secure)
			}
		}
	}
}
