package health

import (
	"time"

	"github.com/gofiber/fiber/v2"
)

// Timeout ของ HTTP server ที่ทุก service + BFF ใช้ร่วมกัน
//
// NOTE: ความหมายใน fasthttp (ที่ Fiber v2 ใช้) ไม่เหมือน net/http:
//   - ReadTimeout  นับตั้งแต่ byte แรกของ request จนอ่าน header + body ครบ
//   - WriteTimeout นับตั้งแต่ handler return จนเขียน response ครบ → "ไม่รวม" เวลาที่ handler ทำงาน
//     (BFF รอ upstream ได้ถึง 30s ตาม http.Client.Timeout โดยไม่โดน WriteTimeout ตัด)
//   - IdleTimeout  เวลารอ request ถัดไปบน keep-alive connection
const (
	// ReadTimeout 5s: body เป็น JSON เล็ก ๆ client ปกติส่งเสร็จในไม่ถึงวินาที
	// WHY: กัน slowloris (ส่ง header ทีละ byte เพื่อจอง connection) และสั้นกว่า ShutdownTimeout
	//   → connection ที่กำลังอ่าน request ค้างอยู่ตอนปิด service ไม่ทำให้ shutdown เกินเวลา
	ReadTimeout = 5 * time.Second

	// WriteTimeout 10s: response ใหญ่สุดราว ๆ หลักร้อย KB → เน็ตมือถือช้า ๆ ก็ยังเขียนทัน
	// WHY: กัน client ที่เปิด connection แล้วไม่ยอมอ่าน response (socket buffer เต็ม → ค้าง goroutine)
	// IMPORTANT: stream ยาว ๆ (SSE /chat ของ BFF) ต้องเลื่อน write deadline เองทีละ chunk
	//   ไม่งั้นโดนตัดกลางคำตอบที่ 10s — ดู chat_handler.go ของ BFF
	WriteTimeout = 10 * time.Second

	// IdleTimeout 120s: ต้อง "มากกว่า" IdleConnTimeout ของ client ที่ต่อเข้ามา
	// WHY: BFF ใช้ http.DefaultTransport (IdleConnTimeout 90s) ยิงเข้า service
	//   ถ้า server ปิด idle connection ก่อน client → client หยิบ connection ที่เพิ่งถูกปิดมาใช้
	//   → POST ได้ EOF / connection reset (net/http ไม่ retry POST ให้) → user เห็น 502 แบบสุ่ม ๆ
	//   ถ้าไม่ตั้งเลย fasthttp จะใช้ ReadTimeout (5s) แทน → เจอปัญหานี้หนักกว่าเดิม
	// ไม่กระทบ graceful shutdown: ShutdownWithTimeout ปิด idle connection ให้ทันทีอยู่แล้ว
	IdleTimeout = 120 * time.Second
)

// ServerConfig เติม Read/Write/IdleTimeout ให้ cfg ถ้ายังไม่ได้ตั้ง (ค่าที่ตั้งมาแล้วคงเดิม)
//
//	app := fiber.New(health.ServerConfig(fiber.Config{ErrorHandler: ...}))
func ServerConfig(cfg fiber.Config) fiber.Config {
	if cfg.ReadTimeout == 0 {
		cfg.ReadTimeout = ReadTimeout
	}
	if cfg.WriteTimeout == 0 {
		cfg.WriteTimeout = WriteTimeout
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = IdleTimeout
	}
	return cfg
}
