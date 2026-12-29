package handler

import (
	"bff/internal/core/dto"
	"bff/internal/core/service"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
)

// fakeAI แทน ai_service: chat กำหนดพฤติกรรม upstream, done ได้ ctx.Err() ตอน upstream ถูกปิด
type fakeAI struct {
	chat func(ctx context.Context, ch chan<- *dto.ChatResponseChunk) error
	done chan error
}

func newFakeAI(chat func(ctx context.Context, ch chan<- *dto.ChatResponseChunk) error) *fakeAI {
	return &fakeAI{chat: chat, done: make(chan error, 1)}
}

func (f *fakeAI) ChatStream(ctx context.Context, _ string, _ string, ch chan<- *dto.ChatResponseChunk) error {
	err := f.chat(ctx, ch)
	f.done <- ctx.Err()
	return err
}

// waitUpstreamClosed รอจน upstream return แล้วคืน ctx.Err() ที่ upstream เห็น
func (f *fakeAI) waitUpstreamClosed(t *testing.T, within time.Duration) error {
	t.Helper()
	select {
	case err := <-f.done:
		return err
	case <-time.After(within):
		t.Fatalf("upstream still running after %v (goroutine/gRPC stream leak)", within)
		return nil
	}
}

// hang จำลอง ai_service ที่ค้าง: ไม่ส่ง chunk และไม่ปิด stream จนกว่า ctx จะจบ
func hang(ctx context.Context, _ chan<- *dto.ChatResponseChunk) error {
	<-ctx.Done()
	return ctx.Err()
}

func startChatServer(t *testing.T, ai *fakeAI, cfg fiber.Config, tune func(h *ChatHandler)) (*fiber.App, string) {
	t.Helper()
	h := NewChatHandler(service.NewChatService(ai), ChatInputLimits{MessageChars: 10, SessionIDChars: 5})
	if tune != nil {
		tune(h)
	}
	cfg.DisableStartupMessage = true
	app := fiber.New(cfg)
	app.Post("/chat", h.Chat)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go app.Listener(ln) //nolint:errcheck
	t.Cleanup(func() { _ = app.ShutdownWithTimeout(time.Second) })
	return app, "http://" + ln.Addr().String() + "/chat"
}

func postChat(t *testing.T, url string) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(`{"message":"hi","session_id":"s1"}`))
	if err != nil {
		t.Fatalf("POST /chat: %v", err)
	}
	return resp
}

func TestChat_UpstreamHangs_StreamEndsAtTimeout(t *testing.T) {
	ai := newFakeAI(hang)
	_, url := startChatServer(t, ai, fiber.Config{}, func(h *ChatHandler) {
		h.streamTimeout = 200 * time.Millisecond
	})

	resp := postChat(t, url)
	body, err := io.ReadAll(resp.Body) // ต้องจบเอง ไม่ค้าง
	resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	if !strings.Contains(string(body), "event: error") || !strings.Contains(string(body), "timed out") {
		t.Errorf("body = %q, want a timeout error event", body)
	}
	if err := ai.waitUpstreamClosed(t, 2*time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("upstream ctx.Err() = %v, want DeadlineExceeded", err)
	}
}

// fasthttp ถือ header ไว้จนกว่าจะมี body chunk แรก → handler ต้อง flush ทันที
// ไม่งั้น fetch() ฝั่ง frontend ค้างรอจนกว่า AI จะส่ง token แรก (หรือ heartbeat 10s)
func TestChat_HeadersSentBeforeFirstToken(t *testing.T) {
	ai := newFakeAI(hang)
	_, url := startChatServer(t, ai, fiber.Config{}, nil)

	start := time.Now()
	resp := postChat(t, url)
	resp.Body.Close()
	if d := time.Since(start); d > time.Second {
		t.Errorf("response headers took %v while upstream was silent, want immediate", d)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
}

func TestChat_ClientDisconnects_UpstreamCancelled(t *testing.T) {
	ai := newFakeAI(func(ctx context.Context, ch chan<- *dto.ChatResponseChunk) error {
		ch <- &dto.ChatResponseChunk{EventType: "chunk", TextContent: "สวัสดี"}
		return hang(ctx, ch) // AI กำลัง "คิด" ต่อ ไม่ส่งอะไรมาอีก
	})
	_, url := startChatServer(t, ai, fiber.Config{}, func(h *ChatHandler) {
		h.heartbeatInterval = 20 * time.Millisecond
	})

	resp := postChat(t, url)
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended before the first chunk: %v", err)
		}
		if strings.HasPrefix(line, "event: chunk") {
			break
		}
	}
	resp.Body.Close() // ปิดก่อนอ่านจบ → net/http ปิด TCP connection = user ปิด tab

	// heartbeat เขียนลง connection ที่ถูกปิด → พัง → handler cancel ctx → upstream หยุด
	if err := ai.waitUpstreamClosed(t, 2*time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("upstream ctx.Err() = %v, want Canceled", err)
	}
}

// server WriteTimeout สั้นกว่าความยาว stream ทั้งก้อน แต่ stream ต้องไม่โดนตัด
// เพราะ handler เลื่อน write deadline ทีละ chunk
func TestChat_LongStreamSurvivesServerWriteTimeout(t *testing.T) {
	const chunks = 8
	ai := newFakeAI(func(ctx context.Context, ch chan<- *dto.ChatResponseChunk) error {
		for i := 0; i < chunks; i++ {
			time.Sleep(50 * time.Millisecond)
			ch <- &dto.ChatResponseChunk{EventType: "chunk", TextContent: "x"}
		}
		ch <- &dto.ChatResponseChunk{EventType: "done"}
		return nil
	})
	// stream ใช้เวลา ~400ms แต่ WriteTimeout ของ server แค่ 150ms
	_, url := startChatServer(t, ai, fiber.Config{WriteTimeout: 150 * time.Millisecond}, nil)

	resp := postChat(t, url)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("stream cut off: %v (body so far %q)", err, body)
	}
	if got := strings.Count(string(body), "event: chunk"); got != chunks {
		t.Errorf("got %d chunks, want %d", got, chunks)
	}
	if !strings.Contains(string(body), "event: done") {
		t.Errorf("body = %q, want done event", body)
	}
}

// stream ที่ค้างอยู่ต้องไม่ทำให้ graceful shutdown (health.ShutdownTimeout 8s) เกินเวลา
func TestChat_ShutdownEndsOpenStream(t *testing.T) {
	ai := newFakeAI(hang)
	app, url := startChatServer(t, ai, fiber.Config{}, nil) // streamTimeout ปกติ 2 นาที

	resp := postChat(t, url)
	defer resp.Body.Close()
	bodyCh := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(resp.Body)
		bodyCh <- string(b)
	}()
	time.Sleep(50 * time.Millisecond) // ให้ stream เริ่มก่อน

	start := time.Now()
	if err := app.ShutdownWithTimeout(3 * time.Second); err != nil {
		t.Fatalf("shutdown with an open chat stream: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("shutdown took %v, want the stream to end right away", d)
	}
	if body := <-bodyCh; !strings.Contains(body, "shutting down") {
		t.Errorf("body = %q, want a shutting-down error event", body)
	}
	if err := ai.waitUpstreamClosed(t, time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("upstream ctx.Err() = %v, want Canceled", err)
	}
}

// limit ใน startChatServer: ข้อความ 10 ตัวอักษร, session_id 5 ตัวอักษร
func TestChat_InputLimits(t *testing.T) {
	tests := []struct {
		name, message, sessionID string
		want                     int
		wantCode                 string
	}{
		// "สวัสดีครับ" = 10 ตัวอักษร แต่ 30 byte → ถ้านับ byte จะถูกปฏิเสธผิดๆ
		{"Thai message exactly at the limit", "สวัสดีครับ", "s1", 200, ""},
		{"one character over", "สวัสดีครับบ", "s1", 400, "message_too_long"},
		{"only spaces", "   ", "s1", 400, ""},
		{"session_id at the limit", "hi", "12345", 200, ""},
		{"session_id too long", "hi", "123456", 400, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ai := newFakeAI(func(context.Context, chan<- *dto.ChatResponseChunk) error { return nil })
			_, url := startChatServer(t, ai, fiber.Config{}, nil)

			payload, _ := json.Marshal(dto.ChatRequest{Message: tt.message, SessionID: tt.sessionID})
			resp, err := http.Post(url, "application/json", strings.NewReader(string(payload)))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != tt.want {
				t.Fatalf("status = %d (%s), want %d", resp.StatusCode, body, tt.want)
			}
			if tt.want == 200 {
				return
			}
			select {
			case <-ai.done:
				t.Error("rejected request still reached ai_service")
			default:
			}
			var got struct {
				Code     string `json:"code"`
				MaxChars int    `json:"max_chars"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if got.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", got.Code, tt.wantCode)
			}
			if tt.wantCode == "message_too_long" && got.MaxChars != 10 {
				t.Errorf("max_chars = %d, want 10", got.MaxChars)
			}
		})
	}
}

// panic ระหว่างคุยกับ ai_service → stream ของคนนั้นจบ แต่ BFF ต้องยังรับคนถัดไปได้
func TestChat_UpstreamPanics_ServerSurvives(t *testing.T) {
	calls := 0
	ai := newFakeAI(func(_ context.Context, ch chan<- *dto.ChatResponseChunk) error {
		calls++
		if calls == 1 {
			panic("bad chunk")
		}
		ch <- &dto.ChatResponseChunk{EventType: "text", TextContent: "second answer"}
		return nil
	})
	_, url := startChatServer(t, ai, fiber.Config{}, nil)

	first := postChat(t, url)
	if _, err := io.ReadAll(first.Body); err != nil { // ต้องจบเอง ไม่ค้างจนครบ streamTimeout
		t.Fatalf("read first stream: %v", err)
	}
	first.Body.Close()

	second := postChat(t, url)
	body, err := io.ReadAll(second.Body)
	second.Body.Close()
	if err != nil || !strings.Contains(string(body), "second answer") {
		t.Fatalf("second chat = %q, %v; want an answer after the first one panicked", body, err)
	}
}
