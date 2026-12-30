package middleware

import (
	"testing"

	"github.com/gofiber/fiber/v2"
)

func newRateLimitedApp(t *testing.T, perClient, perFrontend int, trusted string) *fiber.App {
	t.Helper()
	app := fiber.New()
	for _, h := range RateLimits(perClient, perFrontend, mustProxies(t, trusted)) {
		app.Use(h)
	}
	app.Get("/api/x", func(c *fiber.Ctx) error { return c.SendString("ok") })
	return app
}

// ทางที่ลูกค้าใช้จริง: reverse proxy เติม IP → frontend ส่งต่อ → BFF เห็น connection จาก frontend
func TestRateLimits_OneClientDoesNotBlockAnother(t *testing.T) {
	app := newRateLimitedApp(t, 2, 100, testPeer)

	assertOK(t, do(t, app, "GET", "/api/x", "203.0.113.7"))
	assertOK(t, do(t, app, "GET", "/api/x", "203.0.113.7"))
	assertLimited(t, do(t, app, "GET", "/api/x", "203.0.113.7"), "rate_limit", 60)

	assertOK(t, do(t, app, "GET", "/api/x", "203.0.113.8"))
}

func TestRateLimits_ForgedHeaderDoesNotEscape(t *testing.T) {
	// 172.18.0.9 = พยายามปลอมเป็นเครื่องของเรา เพื่อไปใช้โควตาก้อนใหญ่
	for _, forged := range []string{"9.9.9.9", "172.18.0.9"} {
		t.Run(forged, func(t *testing.T) {
			app := newRateLimitedApp(t, 2, 100, testPeer+", 172.16.0.0/12")
			assertOK(t, do(t, app, "GET", "/api/x", "203.0.113.7"))
			assertOK(t, do(t, app, "GET", "/api/x", "1.1.1.1, 203.0.113.7"))
			assertLimited(t, do(t, app, "GET", "/api/x", forged+", 203.0.113.7"), "rate_limit", 60)
		})
	}
}

// request ที่ Next.js ดึงเองไม่มี X-Forwarded-For ใช้โควตาของตัวเอง ไม่ปนกับลูกค้า และยังมีเพดาน
func TestRateLimits_FrontendHasItsOwnQuota(t *testing.T) {
	app := newRateLimitedApp(t, 1, 3, testPeer)

	assertOK(t, do(t, app, "GET", "/api/x", "203.0.113.7"))
	assertLimited(t, do(t, app, "GET", "/api/x", "203.0.113.7"), "rate_limit", 60)

	for i := 0; i < 3; i++ {
		assertOK(t, do(t, app, "GET", "/api/x"))
	}
	assertLimited(t, do(t, app, "GET", "/api/x"), "rate_limit", 60)

	assertOK(t, do(t, app, "GET", "/api/x", "203.0.113.8"))
}

// dev ไม่ตั้ง TRUSTED_PROXIES: ทุกคนเป็นลูกค้าธรรมดา นับตาม IP ของ connection เหมือนเดิม
func TestRateLimits_NoTrustedProxies(t *testing.T) {
	app := newRateLimitedApp(t, 1, 100, "")

	assertOK(t, do(t, app, "GET", "/api/x"))
	assertLimited(t, do(t, app, "GET", "/api/x", "203.0.113.8"), "rate_limit", 60)
}
