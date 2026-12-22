package middleware

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"testing"

	"github.com/gofiber/fiber/v2"
)

// app.Test ใช้ 0.0.0.0 เป็น IP ของ connection → ใน test นี้มันคือ "proxy ของเรา"
const testPeer = "0.0.0.0"

func mustProxies(t *testing.T, s string) TrustedProxies {
	t.Helper()
	p, err := ParseTrustedProxies(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func do(t *testing.T, app *fiber.App, method, path string, forwardedFor ...string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for _, line := range forwardedFor {
		req.Header.Add("X-Forwarded-For", line)
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestClientIP(t *testing.T) {
	const trusted = testPeer + ", 172.16.0.0/12"

	tests := []struct {
		name    string
		trusted string
		headers []string // หนึ่งตัว = header X-Forwarded-For หนึ่งบรรทัด
		want    string
	}{
		{"direct, no header", "", nil, testPeer},
		{"direct, forged header is ignored", "", []string{"1.1.1.1"}, testPeer},
		{"peer is not the configured proxy", "10.0.0.1", []string{"1.1.1.1"}, testPeer},
		{"proxy overwrites the header (Caddy)", trusted, []string{"203.0.113.7"}, "203.0.113.7"},
		{"proxy appends after a forged value (nginx)", trusted, []string{"1.1.1.1, 203.0.113.7"}, "203.0.113.7"},
		{"proxy adds a second header line (HAProxy)", trusted, []string{"1.1.1.1", "203.0.113.7"}, "203.0.113.7"},
		{"two trusted proxies in a row", trusted, []string{"1.1.1.1, 203.0.113.7, 172.18.0.5"}, "203.0.113.7"},
		{"forged private address is not skipped past the real one", trusted, []string{"172.18.0.9, 203.0.113.7"}, "203.0.113.7"},
		{"unreadable entry stops the walk", trusted, []string{"1.1.1.1, garbage"}, testPeer},
		{"trusted proxy without the header", trusted, nil, testPeer},
		{"IPv4 written as IPv6 is the same client", trusted, []string{"::ffff:203.0.113.7"}, "203.0.113.7"},
		{"IPv6 client", trusted, []string{"2001:db8::1"}, "2001:db8::1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxies := mustProxies(t, tt.trusted)
			var got netip.Addr
			app := fiber.New()
			app.Get("/", func(c *fiber.Ctx) error {
				got = proxies.ClientIP(c)
				return nil
			})
			do(t, app, "GET", "/", tt.headers...)
			if got.String() != tt.want {
				t.Errorf("ClientIP = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestParseTrustedProxies_RejectsTypos(t *testing.T) {
	for _, s := range []string{"172.16.0.0/33", "caddy", "10.0.0.1;10.0.0.2"} {
		if _, err := ParseTrustedProxies(s); err == nil {
			t.Errorf("ParseTrustedProxies(%q) = nil error, want an error", s)
		}
	}
}

func newLimitedApp(t *testing.T, perMinute, perDay int, trusted string) *fiber.App {
	t.Helper()
	app := fiber.New()
	ok := func(c *fiber.Ctx) error { return c.SendString("ok") }
	app.Post("/chat", append(ChatLimits(perMinute, perDay, mustProxies(t, trusted)), ok)...)
	app.Get("/other", ok)
	return app
}

// assertLimited ตรวจ 429 ครบทั้ง status, Retry-After และ code ที่หน้าเว็บใช้เลือกข้อความ
func assertLimited(t *testing.T, resp *http.Response, code string, maxRetry int) {
	t.Helper()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	header, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil || header < 1 || header > maxRetry {
		t.Errorf("Retry-After = %q, want 1..%d seconds", resp.Header.Get("Retry-After"), maxRetry)
	}
	var body struct {
		Error      string `json:"error"`
		Code       string `json:"code"`
		RetryAfter int    `json:"retry_after"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Code != code || body.Error == "" || body.RetryAfter != header {
		t.Errorf("body = %+v, want code %q and retry_after %d", body, code, header)
	}
}

func assertOK(t *testing.T, resp *http.Response) {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestChatLimits_PerMinute(t *testing.T) {
	app := newLimitedApp(t, 2, 100, testPeer)

	assertOK(t, do(t, app, "POST", "/chat", "203.0.113.7"))
	assertOK(t, do(t, app, "POST", "/chat", "203.0.113.7"))
	assertLimited(t, do(t, app, "POST", "/chat", "203.0.113.7"), "chat_minute_limit", 60)

	assertOK(t, do(t, app, "POST", "/chat", "203.0.113.8")) // คนอื่นไม่โดนไปด้วย
	assertOK(t, do(t, app, "GET", "/other", "203.0.113.7")) // route อื่นไม่โดน
}

func TestChatLimits_PerDay(t *testing.T) {
	app := newLimitedApp(t, 100, 2, testPeer)

	assertOK(t, do(t, app, "POST", "/chat", "203.0.113.7"))
	assertOK(t, do(t, app, "POST", "/chat", "203.0.113.7"))
	assertLimited(t, do(t, app, "POST", "/chat", "203.0.113.7"), "chat_day_limit", 24*60*60)
}

// ผู้โจมตีส่ง X-Forwarded-For ใหม่ทุกครั้ง ต้องยังถูกนับเป็นคนเดิม ทั้งตอนต่อตรงและหลัง proxy ที่เติมต่อท้าย
func TestChatLimits_ForgedHeaderDoesNotEscape(t *testing.T) {
	tests := []struct {
		name, trusted, header string
	}{
		{"direct connection", "", "9.9.9.%d"},
		{"behind an appending proxy", testPeer, "9.9.9.%d, 203.0.113.7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := newLimitedApp(t, 2, 100, tt.trusted)
			for i := 0; i < 2; i++ {
				assertOK(t, do(t, app, "POST", "/chat", fmt.Sprintf(tt.header, i)))
			}
			assertLimited(t, do(t, app, "POST", "/chat", fmt.Sprintf(tt.header, 99)), "chat_minute_limit", 60)
		})
	}
}

// IPv6 บ้านเดียวกัน (/64) เปลี่ยนเลขท้ายไปเรื่อยๆ ต้องนับเป็นคนเดียว แต่คนละ /64 เป็นคนละคน
func TestChatLimits_IPv6CountedPerNetwork(t *testing.T) {
	app := newLimitedApp(t, 1, 100, testPeer)

	assertOK(t, do(t, app, "POST", "/chat", "2001:db8:0:1::1"))
	assertLimited(t, do(t, app, "POST", "/chat", "2001:db8:0:1::2"), "chat_minute_limit", 60)
	assertOK(t, do(t, app, "POST", "/chat", "2001:db8:0:2::1"))
}

// บันทึกว่าทำไมไม่ใช้ c.IP() ของ Fiber: มันเชื่อค่าซ้ายสุดซึ่งผู้ใช้ปลอมได้ แม้ตั้ง TrustedProxies ถูกต้องแล้ว
// ถ้าวันหนึ่ง test นี้แดงหลังอัปเดต Fiber แปลว่า Fiber แก้แล้ว อาจเลิกใช้ ClientIP ของเราเองได้
func TestFiberBuiltinIPTrustsForgedValue(t *testing.T) {
	var got string
	app := fiber.New(fiber.Config{
		EnableTrustedProxyCheck: true,
		TrustedProxies:          []string{testPeer},
		ProxyHeader:             fiber.HeaderXForwardedFor,
		EnableIPValidation:      true,
	})
	app.Get("/", func(c *fiber.Ctx) error {
		got = c.IP()
		return nil
	})
	do(t, app, "GET", "/", "1.1.1.1, 203.0.113.7")
	if got != "1.1.1.1" {
		t.Errorf("c.IP() = %q, expected Fiber v2 to return the forged 1.1.1.1", got)
	}
}
