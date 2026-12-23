package middleware

import (
	"jwtutils"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestGatewayAuth_ProtectedRoute(t *testing.T) {
	jwtService := jwtutils.NewJWTService("test-secret", "test")
	access, err := jwtService.GenerateToken(1, "user", jwtutils.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := jwtService.GenerateToken(1, "user", jwtutils.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}

	app := fiber.New()
	app.Use(GatewayAuth(jwtService))
	app.Get("/api/orders", func(c *fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })

	cases := []struct {
		name, header string
		want         int
	}{
		{"no header", "", fiber.StatusUnauthorized},
		// เคยทำให้ BFF ดับทั้งตัว (nil pointer ใน ValidateToken)
		{"token without dots", "Bearer abc", fiber.StatusUnauthorized},
		{"not a bearer token", "abc", fiber.StatusUnauthorized},
		{"refresh token", "Bearer " + refresh, fiber.StatusUnauthorized},
		{"access token", "Bearer " + access, fiber.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/api/orders", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}
