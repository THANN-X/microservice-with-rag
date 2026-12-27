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

// ลูกค้ากับ admin อยู่คนละตารางและนับเลขจาก 1 เหมือนกัน แต่ service ข้างในเห็นแค่ X-User-ID
// → token ทั้งสองใบข้างล่างเป็นเลข 1 เท่ากันโดยตั้งใจ
func TestGatewayAuth_CustomerAndAdminRoutes(t *testing.T) {
	jwtService := jwtutils.NewJWTService("test-secret", "test")
	tokens := map[string]string{}
	for _, role := range []string{"customer", "admin"} {
		token, err := jwtService.GenerateToken(1, role, jwtutils.AccessToken)
		if err != nil {
			t.Fatal(err)
		}
		tokens[role] = token
	}

	app := fiber.New()
	app.Use(GatewayAuth(jwtService))
	app.Use(func(c *fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })

	const ok, forbidden = fiber.StatusOK, fiber.StatusForbidden
	cases := []struct {
		method, path    string
		customer, admin int
	}{
		// ของส่วนตัวของลูกค้า: ถ้า admin ผ่านได้จะเป็นการแตะของลูกค้าที่เลขตรงกัน
		{"GET", "/api/cart", ok, forbidden},
		{"POST", "/api/cart/items", ok, forbidden},
		{"DELETE", "/api/cart/items/5", ok, forbidden},
		{"POST", "/api/orders", ok, forbidden},
		{"GET", "/api/orders/abc", ok, forbidden},
		{"POST", "/api/orders/abc/pay", ok, forbidden},
		{"GET", "/api/order-history", ok, forbidden},
		{"GET", "/api/order-history/abc", ok, forbidden},
		// router ของ Fiber ไม่สนตัวพิมพ์เล็กใหญ่ → กฎต้องไม่สนด้วย ไม่งั้นพิมพ์ตัวใหญ่ก็อ้อมได้
		{"GET", "/api/Cart", ok, forbidden},
		{"POST", "/API/ORDERS", ok, forbidden},
		{"GET", "/api/order-history/Admin", forbidden, ok},

		// ทุก route ที่หน้า admin เรียกจริง ต้องไม่โดนกฎของลูกค้าไปด้วย
		{"GET", "/api/auth/auth/me", ok, ok},
		{"POST", "/api/orders/admin/abc/cancel", forbidden, ok},
		{"GET", "/api/order-history/admin", forbidden, ok},
		{"GET", "/api/order-history/admin/abc", forbidden, ok},
		{"GET", "/api/order-history/admin/stats", forbidden, ok},
		{"POST", "/api/products/admin", forbidden, ok},
		{"PATCH", "/api/products/admin/1/variants/2/active", forbidden, ok},
		{"PUT", "/api/categories/admin/1", forbidden, ok},
		{"DELETE", "/api/attributes/admin/1", forbidden, ok},
		{"GET", "/api/products", ok, ok},
		{"GET", "/api/categories", ok, ok},
		{"GET", "/api/attributes", ok, ok},
	}
	for _, tc := range cases {
		for role, want := range map[string]int{"customer": tc.customer, "admin": tc.admin} {
			t.Run(role+" "+tc.method+" "+tc.path, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, tc.path, nil)
				req.Header.Set("Authorization", "Bearer "+tokens[role])
				resp, err := app.Test(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != want {
					t.Errorf("status = %d, want %d", resp.StatusCode, want)
				}
			})
		}
	}
}
