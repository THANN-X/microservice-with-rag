package handler

import (
	"bff/internal/core/dto"
	"bff/internal/core/service"
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"logs"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gofiber/fiber/v2"
)

const (
	// chatStreamTimeout เวลาสูงสุดของคำตอบหนึ่งครั้ง นับจากเริ่ม stream
	// WHY 2 นาที? คำตอบ RAG ปกติจบใน 10-60 วินาที → เผื่อ 2 เท่า
	//   ถ้า ai_service ค้าง (ไม่ส่ง chunk และไม่ปิด stream) จะถูกตัดที่นี่ แทนที่จะค้าง goroutine + gRPC stream ตลอดไป
	// NOTE: ต้องมากกว่าเวลาที่ ai_service รอ Gemini (CHAT_REWRITE_TIMEOUT_SECONDS + CHAT_ANSWER_IDLE_TIMEOUT_SECONDS
	//   = 23s) มาก ๆ ไม่งั้นผู้ใช้เห็น "AI response timed out" แทนข้อความของ ai_service
	chatStreamTimeout = 2 * time.Minute

	// chatHeartbeatInterval ส่ง SSE comment (": ping") ทุกช่วงนี้ตอน upstream เงียบ
	// WHY ต้องมี? fasthttp รู้ว่า client หลุดก็ต่อเมื่อ "เขียน" ลง connection แล้วพังเท่านั้น
	//   ถ้า AI กำลังคิดนาน ๆ และเราไม่เขียนอะไรเลย → client ปิด tab ไปแล้วเราก็ยังไม่รู้จนกว่า chunk ถัดไปจะมา
	//   frontend ข้าม block ที่ไม่มี "data: " อยู่แล้ว → ping ไม่โผล่ในหน้าจอ
	// WHY 5 วินาที? รู้ว่าหลุดหลัง 2-3 รอบ heartbeat (ดู streamChunks) → ปล่อย upstream ค้างไม่เกิน ~15s
	//   ping ละ 8 byte → ต้นทุนแทบเป็นศูนย์
	chatHeartbeatInterval = 5 * time.Second

	// chatWriteTimeout เวลาที่ให้เขียนลง connection ให้เสร็จ นับใหม่ทุกครั้งที่ส่ง chunk หรือ ping
	// WHY ไม่ใช้ WriteTimeout ของ server ตรง ๆ? fasthttp ตั้ง write deadline ครั้งเดียวก่อนเขียน response
	//   ทั้งก้อน (รวม stream) → stream ที่ยาวกว่า WriteTimeout จะโดนตัดกลางคำตอบ
	//   เลยเลื่อน deadline ออกไปทีละ chunk แทน: client ที่ยังอ่านอยู่ stream ได้ถึง chatStreamTimeout
	// NOTE: client ที่หยุดอ่าน (เน็ตหลุดแบบไม่ส่ง RST) โดนตัดใน ~15-40s หลัง socket เต็ม ไม่ใช่ 15s เสมอไป
	//   pipe ของ fasthttp พักได้อีก 4 chunk → ระหว่างที่ pipe ยังไม่เต็ม ทุก chunk/ping ยังเลื่อน deadline ต่อได้
	//     AI ส่ง chunk ถี่ ๆ: pipe เต็มทันที           → ~15s
	//     AI เงียบ มีแต่ ping: ping 5 ครั้ง (25s) + 15s → ~40s
	chatWriteTimeout = 15 * time.Second
)

// writeDeadliner คือส่วนของ net.Conn ที่ stream ต้องใช้ — แยกออกมาให้ test ส่ง fake ได้
type writeDeadliner interface {
	SetWriteDeadline(t time.Time) error
}

// ChatInputLimits ความยาวสูงสุดของข้อมูลที่ client ส่งมา นับเป็นตัวอักษร
type ChatInputLimits struct {
	MessageChars   int
	SessionIDChars int
}

type ChatHandler struct {
	svc               *service.ChatService
	limits            ChatInputLimits
	streamTimeout     time.Duration
	heartbeatInterval time.Duration
	writeTimeout      time.Duration
}

func NewChatHandler(svc *service.ChatService, limits ChatInputLimits) *ChatHandler {
	return &ChatHandler{
		svc:               svc,
		limits:            limits,
		streamTimeout:     chatStreamTimeout,
		heartbeatInterval: chatHeartbeatInterval,
		writeTimeout:      chatWriteTimeout,
	}
}

func (h *ChatHandler) Chat(c *fiber.Ctx) error {
	var req dto.ChatRequest
	if err := c.BodyParser(&req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"error": "invalid request body",
		})
	}

	// ช่องว่างล้วนก็เสียค่า Gemini เท่าคำถามจริง
	if strings.TrimSpace(req.Message) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"error": "message is required",
		})
	}

	// WHY RuneCountInString ไม่ใช่ len()? len() นับ byte และอักษรไทยหนึ่งตัวคือ 3 byte
	//   ถ้าใช้ len() เพดาน 500 จะเหลือราว 166 ตัวอักษรไทย
	if utf8.RuneCountInString(req.Message) > h.limits.MessageChars {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"error":     fmt.Sprintf("message is too long (max %d characters)", h.limits.MessageChars),
			"code":      "message_too_long",
			"max_chars": h.limits.MessageChars,
		})
	}

	// ai_service เก็บ session_id เป็น key ใน memory และเขียนลง log → ไม่ให้ยาวตามใจ client
	if utf8.RuneCountInString(req.SessionID) > h.limits.SessionIDChars {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"error": fmt.Sprintf("session_id is too long (max %d characters)", h.limits.SessionIDChars),
		})
	}

	c.Set("Content-Type", "text/event-stream")
	c.Set("Cache-Control", "no-cache")
	c.Set("Connection", "keep-alive")
	c.Set("Transfer-Encoding", "chunked")

	// IMPORTANT: ดึงค่าจาก RequestCtx ตอนนี้ ก่อน handler return
	//   fasthttp ห้ามแตะ RequestCtx จากใน stream writer (มันรันใน goroutine อื่น และ ctx ถูก recycle ได้)
	//   - conn: ใช้เลื่อน write deadline ทีละ chunk
	//   - shutdown: channel ที่ fasthttp ปิดตอน server.Shutdown → ตัด stream ให้ graceful shutdown จบทันเวลา
	fctx := c.Context()
	conn := fctx.Conn()
	shutdown := fctx.Done()

	// WHY ไม่ derive จาก c.UserContext()?
	//   stream writer รันหลัง handler return → context ที่ผูกกับ handler (ถ้ามี middleware cancel ตอนจบ)
	//   จะถูก cancel ก่อนเริ่ม stream ด้วยซ้ำ → ใช้ context ของตัวเองที่มีเพดานเวลา chatStreamTimeout
	streamCtx, cancel := context.WithTimeout(context.Background(), h.streamTimeout)

	fctx.SetBodyStreamWriter(func(w *bufio.Writer) {
		// cancel ตอน writer จบไม่ว่าด้วยเหตุผลใด → gRPC stream ไปยัง ai_service ถูกปิด
		// และ goroutine ด้านล่างเลิกส่ง chunk (ChatStream ต้อง select ctx.Done() ตอนส่ง)
		defer cancel()
		// WHY ดักทั้งสอง goroutine? health.Recover ครอบแค่ handler ซึ่งจบไปแล้ว
		//   ถ้าไม่ดัก แชตของคนเดียวพัง = BFF ดับ = ทั้งเว็บใช้ไม่ได้
		defer logs.Recover("bff: chat stream writer")
		ch := make(chan *dto.ChatResponseChunk)

		go func() {
			defer close(ch)
			defer logs.Recover("bff: chat upstream")
			_ = h.svc.ChatStream(streamCtx, &req, ch)
		}()

		h.streamChunks(streamCtx, w, conn, shutdown, ch)
	})

	return nil
}

// streamChunks เขียน chunk จาก ch ออกเป็น SSE จนกว่าจะเกิดอย่างใดอย่างหนึ่ง:
//   - upstream จบปกติ (ch ถูกปิด)
//   - client หลุด (เขียน/flush แล้วได้ error)
//   - ครบ streamTimeout (ctx หมดเวลา)
//   - server กำลังปิด (shutdown ถูกปิด)
//
// How client disconnect ถูกตรวจจับ:
//
//	w ไม่ได้ต่อกับ socket ตรง ๆ — fasthttp ต่อ w เข้ากับ in-memory pipe แล้วให้ goroutine ของ server
//	อ่านจาก pipe ไปเขียนลง socket แบบ chunked
//	client ปิด connection → server เขียน socket พัง (connection reset / broken pipe / write deadline)
//	→ fasthttp ปิด pipe ฝั่งอ่าน → w.Flush() ของเราได้ error → return → defer cancel() ปิด upstream
//	ทำไมรู้ช้าไป 2-3 รอบ (วัดจริง: heartbeat 10s, client หลุดวินาทีที่ 3 → upstream ถูก cancel วินาทีที่ 30):
//	  รอบ 1: ลง kernel buffer ผ่าน (TCP ยังไม่รู้ว่าอีกฝั่งปิด) → อีกฝั่งตอบ RST กลับมา
//	  รอบ 2: w.Flush() ลง pipe ผ่าน แต่ server เขียน socket พัง → ปิด pipe
//	  รอบ 3: w.Flush() ลง pipe ที่ปิดแล้ว → error → เราเพิ่งรู้ตรงนี้
//	→ ถ้าไม่มี heartbeat และ upstream เงียบ จะไม่มีวันรู้จนครบ streamTimeout
func (h *ChatHandler) streamChunks(ctx context.Context, w *bufio.Writer, conn writeDeadliner, shutdown <-chan struct{}, ch <-chan *dto.ChatResponseChunk) {
	// WHY เขียน comment ทันที? fasthttp ถือ response header ไว้ใน buffer จนกว่าจะมี body chunk แรก
	//   ถ้า AI ใช้เวลาคิด 5 วินาทีก่อน token แรก → fetch() ฝั่ง frontend ค้างรอ header 5 วินาทีด้วย
	if err := h.write(w, conn, ": connected\n\n"); err != nil {
		return
	}

	heartbeat := time.NewTicker(h.heartbeatInterval)
	defer heartbeat.Stop()

	for {
		select {
		case chunk, ok := <-ch:
			if !ok {
				return
			}
			if err := h.writeEvent(w, conn, chunk); err != nil {
				return // client disconnected
			}
		case <-heartbeat.C:
			if err := h.write(w, conn, ": ping\n\n"); err != nil {
				return // client disconnected
			}
		case <-ctx.Done():
			_ = h.writeEvent(w, conn, &dto.ChatResponseChunk{EventType: "error", TextContent: "AI response timed out"})
			return
		case <-shutdown:
			_ = h.writeEvent(w, conn, &dto.ChatResponseChunk{EventType: "error", TextContent: "server is shutting down, please retry"})
			return
		}
	}
}

func (h *ChatHandler) writeEvent(w *bufio.Writer, conn writeDeadliner, chunk *dto.ChatResponseChunk) error {
	data, err := json.Marshal(chunk)
	if err != nil {
		return nil // ข้าม chunk ที่ marshal ไม่ได้ ไม่ใช่ความผิดของ client
	}
	return h.write(w, conn, fmt.Sprintf("event: %s\ndata: %s\n\n", chunk.EventType, data))
}

// write เลื่อน write deadline ของ connection ออกไป writeTimeout แล้วเขียน + flush
func (h *ChatHandler) write(w *bufio.Writer, conn writeDeadliner, s string) error {
	if conn != nil {
		_ = conn.SetWriteDeadline(time.Now().Add(h.writeTimeout))
	}
	if _, err := w.WriteString(s); err != nil {
		return err
	}
	return w.Flush()
}
