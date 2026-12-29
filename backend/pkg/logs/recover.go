package logs

import (
	"fmt"
	"runtime/debug"

	"go.uber.org/zap"
)

// WHY ต้องดัก panic เอง?
//   - panic ใน goroutine ไหนก็ตามที่ไม่มีใครดัก Go จะปิด "ทั้ง process" ไม่ใช่แค่ goroutine นั้น
//     → order ใบเดียวที่ข้อมูลแปลก ทำให้ทุก request และทุก worker ใน service เดียวกันดับไปด้วย
//   - fasthttp (ที่ Fiber ใช้) และ sarama ไม่ดัก panic ให้ ต่างจาก net/http
//
// WHY อยู่ใน package logs? ทุก service ใช้อยู่แล้ว และหน้าที่หลักคือ "จดว่าพังตรงไหน" ก่อนไปต่อ

// Recover ดัก panic แล้ว log พร้อม stack ใช้กับ goroutine ที่ไม่มีใครรอรับ error
//
//	go func() {
//		defer logs.Recover("chat stream")
//		...
//	}()
//
// NOTE: ต้องเขียน `defer logs.Recover(...)` ตรงๆ ถ้าเรียกซ้อนอยู่ใน func อื่นที่ defer ไว้ recover() จะไม่ทำงาน
func Recover(name string) {
	if r := recover(); r != nil {
		logPanic(name, r)
	}
}

// Protect เรียก fn แล้วเปลี่ยน panic เป็น error → ผู้เรียกจัดการเหมือน error ปกติ (retry / DLQ / ข้ามไปตัวถัดไป)
func Protect(name string, fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logPanic(name, r)
			err = fmt.Errorf("%s: panic: %v", name, r)
		}
	}()
	return fn()
}

func logPanic(name string, r any) {
	// debug.Stack ตอนนี้ยังมีบรรทัดที่ panic อยู่ เพราะ stack ยังไม่ถูกคลายจนกว่า defer จะจบ
	log.Error(fmt.Sprintf("%s: recovered from panic: %v", name, r), zap.String("stack", string(debug.Stack())))
}
