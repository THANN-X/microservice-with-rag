package health

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestRecover(t *testing.T) {
	app := fiber.New()
	app.Use(Recover("test"))
	app.Get("/panic", func(*fiber.Ctx) error { panic("secret detail") })
	app.Get("/teapot", func(*fiber.Ctx) error { return fiber.NewError(fiber.StatusTeapot, "teapot") })
	app.Get("/ok", func(c *fiber.Ctx) error { return c.SendString("ok") })

	get := func(path string) (int, string) {
		t.Helper()
		res, err := app.Test(httptest.NewRequest("GET", path, nil))
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}

	code, body := get("/panic")
	if code != 500 || !strings.Contains(body, "internal server error") {
		t.Errorf("/panic = %d %s, want 500", code, body)
	}
	if strings.Contains(body, "secret detail") {
		t.Errorf("ข้อความของ panic หลุดไปถึง client: %s", body)
	}
	// error ปกติต้องไปถึง ErrorHandler เหมือนไม่มี middleware นี้
	if code, body := get("/teapot"); code != fiber.StatusTeapot || body != "teapot" {
		t.Errorf("/teapot = %d %s, want 418 teapot", code, body)
	}
	if code, _ := get("/missing"); code != 404 {
		t.Errorf("/missing = %d, want 404", code)
	}
	if code, body := get("/ok"); code != 200 || body != "ok" {
		t.Errorf("/ok = %d %s", code, body)
	}
}
