package middleware

import (
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/limiter"
)

// RateLimits คืน middleware ที่จำกัดจำนวน request ต่อนาทีของทุก route แยกเป็นรายคน
//
// WHY ไม่ใช้ค่า default ของ limiter (c.IP())? browser เรียก /api ผ่าน frontend (rewrites ของ Next.js)
//
//	BFF จึงเห็น IP ของ frontend ทุกครั้ง → คนเดียวยิงครบ คนอื่นได้ 429 ทั้งร้าน รวมถึงหน้า login
//
// WHY ต้องมีโควตาของ frontend แยก? ตอน render หน้าร้าน server ของ Next.js ดึงสินค้าเอง (server-fetch.ts)
//
//	request พวกนี้ไม่มี IP ลูกค้าติดมา ลูกค้าทุกคนจึงใช้โควตานี้ร่วมกัน ถ้าให้เท่าคนเดียว
//	วันที่คนเข้าเยอะหน้าร้านจะขึ้นว่าไม่มีสินค้า แต่ยังต้องมีเพดาน เพราะใครก็สั่งให้ Next.js render ได้
//
// NOTE: reverse proxy ต้องเติม X-Forwarded-For ให้ Next.js ส่งต่อ header นี้แต่ไม่ได้เติมเอง
//
//	ถ้าลืมตั้ง ลูกค้าทุกคนจะไปรวมอยู่ในโควตาของ frontend
func RateLimits(perClient, perFrontend int, proxies TrustedProxies) []fiber.Handler {
	key := func(c *fiber.Ctx) string { return clientKey(proxies.ClientIP(c)) }

	// ไล่จนสุดแล้วยังเป็นเครื่องของเราเอง = ไม่มี IP ลูกค้าติดมา
	fromFrontend := func(c *fiber.Ctx) bool { return proxies.contains(proxies.ClientIP(c)) }

	// limiter หนึ่งตัวมี Max ได้ค่าเดียว จึงใช้สองตัว แต่ละ request ถูกนับแค่ตัวเดียว
	return []fiber.Handler{
		limiter.New(limiter.Config{
			Next:         fromFrontend,
			Max:          perClient,
			Expiration:   time.Minute,
			KeyGenerator: key,
			LimitReached: limitReached("rate_limit", "too many requests, please slow down"),
		}),
		limiter.New(limiter.Config{
			Next:         func(c *fiber.Ctx) bool { return !fromFrontend(c) },
			Max:          perFrontend,
			Expiration:   time.Minute,
			KeyGenerator: key,
			LimitReached: limitReached("rate_limit", "too many requests, please slow down"),
		}),
	}
}
