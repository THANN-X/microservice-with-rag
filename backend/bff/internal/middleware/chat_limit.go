package middleware

import (
	"net/netip"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/limiter"
)

// ChatLimits คืน middleware ที่จำกัดจำนวนคำถามต่อผู้ใช้หนึ่งคน สำหรับ POST /chat เท่านั้น
//
// WHY ต้องแยกจาก rate limiter รวม (500/นาที)? ทุกคำถามคือเงินค่า Gemini แต่ route อื่นแค่อ่าน DB
// WHY สองช่วงเวลา? ต่อนาทีกันสคริปต์ยิงรัว ต่อวันกันคนที่ยิงช้าๆ แต่ทั้งวัน
// WHY ใช้ IP ไม่ใช้ session_id? session_id มาจาก client เปลี่ยนใหม่ทุก request ก็หลุด limit แล้ว
//
// NOTE: ตัวนับอยู่ใน memory ของ BFF → restart แล้วเริ่มนับใหม่ และถ้ารันหลาย instance จะนับแยกกัน
// NOTE: ช่วงต่อวันคือ 24 ชั่วโมงนับจากคำถามแรกของคนนั้น ไม่ใช่ตัดตอนเที่ยงคืน
func ChatLimits(perMinute, perDay int, proxies TrustedProxies) []fiber.Handler {
	key := func(c *fiber.Ctx) string { return clientKey(proxies.ClientIP(c)) }

	// ลำดับสำคัญ: request ที่ติด limit ต่อนาทีจะไม่ไปถึงตัวนับต่อวัน
	return []fiber.Handler{
		limiter.New(limiter.Config{
			Max:          perMinute,
			Expiration:   time.Minute,
			KeyGenerator: key,
			LimitReached: limitReached("chat_minute_limit", "too many chat messages, please slow down"),
		}),
		limiter.New(limiter.Config{
			Max:          perDay,
			Expiration:   24 * time.Hour,
			KeyGenerator: key,
			LimitReached: limitReached("chat_day_limit", "daily chat message limit reached"),
		}),
	}
}

// clientKey แปลง IP เป็นหน่วยที่ใช้นับ
// WHY IPv6 นับเป็นก้อน /64? บ้านหนึ่งหลังได้ IPv6 มาอย่างน้อยหนึ่ง /64 = 2^64 เลข
//
//	ถ้านับทีละเลข คนเดียวเปลี่ยน IP ไปเรื่อยๆ ก็หลุด limit ได้ไม่จำกัด
func clientKey(addr netip.Addr) string {
	if addr.Is6() {
		if prefix, err := addr.WithZone("").Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return addr.String()
}

// limitReached ตอบ 429 โดย limiter ตั้ง header Retry-After ไว้ให้แล้ว
// WHY ใส่ retry_after ใน body ซ้ำ? หน้าเว็บอยู่คนละ origin อ่าน header นี้ไม่ได้ถ้า CORS ไม่ได้ expose
func limitReached(code, message string) fiber.Handler {
	return func(c *fiber.Ctx) error {
		retryAfter, _ := strconv.Atoi(c.GetRespHeader(fiber.HeaderRetryAfter))
		return c.Status(fiber.StatusTooManyRequests).JSON(fiber.Map{
			"error":       message,
			"code":        code,
			"retry_after": retryAfter,
		})
	}
}
