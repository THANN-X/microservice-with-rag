package port

import (
	"bff/internal/core/dto"
	"context"
)

// AIClientPort stream คำตอบจาก AI ลง ch จนจบ แล้ว return
// IMPORTANT: ทุกการส่งลง ch ต้อง select กับ ctx.Done() — พอ client หลุด handler จะเลิกอ่าน ch
// แล้ว cancel ctx ถ้าส่งแบบไม่ select จะ block ค้างตลอดไป
type AIClientPort interface {
	ChatStream(ctx context.Context, message string, sessionID string, ch chan<- *dto.ChatResponseChunk) error
}
