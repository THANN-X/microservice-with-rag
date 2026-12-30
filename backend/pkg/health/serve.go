package health

import (
	"fmt"
	"logs"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v2"
)

// ShutdownTimeout เวลาที่ให้ request ที่ค้างอยู่ทำงานให้เสร็จก่อนตัดทิ้ง
// WHY 8 วินาที? ต้องจบก่อน Docker ส่ง SIGKILL ซึ่ง docker-compose.yml ตั้งไว้ที่ 15s (stop_grace_period)
//
//	อย่าพึ่งค่าเริ่มต้นของ Docker: วัดบน Docker Desktop 29.9.2 ได้ราว 3.6s ไม่ใช่ 10s ตามคู่มือ
//	ถ้าจะเพิ่มค่านี้ต้องเพิ่ม stop_grace_period ให้มากกว่าด้วย
const ShutdownTimeout = 8 * time.Second

// Serve รัน app ที่ addr จนกว่าจะได้ SIGINT/SIGTERM แล้วปิดแบบ graceful:
//  1. /readyz ตอบ 503 → load balancer เลิกส่ง request ใหม่มา
//  2. หยุดรับ connection ใหม่ รอ request ที่ค้างอยู่ทำงานให้เสร็จ (สูงสุด ShutdownTimeout)
//  3. return → main ค่อยหยุด background worker (Kafka consumer, outbox) และปิด DB ผ่าน defer
//
// WHY ปิด HTTP ก่อน worker? request ที่กำลังทำอยู่อาจยังต้องเขียน DB / outbox
//
// คืน error ถ้า Listen พัง (เช่น port ถูกใช้อยู่) → main ต้อง exit แทนการค้างรอ signal ที่ไม่มีวันมา
func (c *Checker) Serve(app *fiber.App, addr string) error {
	listenErr := make(chan error, 1)
	go func() {
		listenErr <- app.Listen(addr)
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(quit)

	select {
	case err := <-listenErr:
		return fmt.Errorf("%s: listen on %s: %w", c.service, addr, err)
	case sig := <-quit:
		logs.Info(fmt.Sprintf("%s: received %s, shutting down", c.service, sig))
	}

	c.MarkShuttingDown()
	if err := app.ShutdownWithTimeout(ShutdownTimeout); err != nil {
		return fmt.Errorf("%s: graceful shutdown: %w", c.service, err)
	}
	logs.Info(fmt.Sprintf("%s: HTTP server stopped", c.service))
	return nil
}
