package health

import (
	"fmt"
	"logs"

	"github.com/gofiber/fiber/v2"
)

// Recover เป็น middleware ที่เปลี่ยน panic ใน handler เป็น 500 ของ request นั้น request เดียว
// ต้อง app.Use เป็นตัวแรกหลัง fiber.New → ครอบ middleware และ route ทุกตัวที่ลงทะเบียนทีหลัง
//
// WHY ไม่ใช้ middleware/recover ของ Fiber? ตัวนั้นส่งข้อความของ panic ต่อให้ ErrorHandler
//
//	ซึ่ง ErrorHandler ค่าเริ่มต้นตอบข้อความนั้นกลับไปให้ client เห็น (ชื่อ field / รายละเอียดภายใน)
//	ตัวนี้เก็บรายละเอียดไว้ใน log อย่างเดียว
//
// NOTE: ไม่ครอบ stream writer (SSE) เพราะ fasthttp รันมันใน goroutine อื่นหลัง handler จบแล้ว
//
//	→ ต้อง defer logs.Recover เองใน writer (ดู chat_handler.go ของ BFF)
func Recover(service string) fiber.Handler {
	return func(c *fiber.Ctx) error {
		var handlerErr error
		// WHY จำ error ของ handler แยก? error ปกติ (404, validation) ต้องไปถึง ErrorHandler เหมือนเดิม
		if err := logs.Protect(fmt.Sprintf("%s: %s %s", service, c.Method(), c.Path()), func() error {
			handlerErr = c.Next()
			return nil
		}); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "internal server error"})
		}
		return handlerErr
	}
}
