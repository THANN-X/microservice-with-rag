package client

import (
	"bff/internal/adapter/client/aipb"
	"bff/internal/core/dto"
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// endlessAI ส่ง chunk ไปเรื่อย ๆ จนกว่า client จะปิด stream
type endlessAI struct {
	aipb.UnimplementedAIChatServiceServer
}

func (endlessAI) Chat(_ *aipb.ChatRequest, stream aipb.AIChatService_ChatServer) error {
	for {
		if err := stream.Send(&aipb.ChatResponse{EventType: "chunk", TextContent: "x"}); err != nil {
			return err
		}
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func newBufconnClient(t *testing.T) *AIGRPCClient {
	t.Helper()
	ln := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	aipb.RegisterAIChatServiceServer(srv, endlessAI{})
	go srv.Serve(ln) //nolint:errcheck
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return ln.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &AIGRPCClient{conn: conn, client: aipb.NewAIChatServiceClient(conn)}
}

// ผู้อ่าน ch (chat handler) เลิกอ่านเมื่อ client หลุด แล้ว cancel ctx
// ChatStream ต้อง return แทนที่จะ block ส่ง chunk ค้างตลอดไป
func TestChatStream_ReturnsWhenReaderStopsAndCtxCancelled(t *testing.T) {
	c := newBufconnClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan *dto.ChatResponseChunk)

	returned := make(chan error, 1)
	go func() { returned <- c.ChatStream(ctx, "hi", "s1", ch) }()

	select {
	case <-ch: // อ่าน chunk แรก แล้ว "หลุด" — ไม่อ่าน ch อีกเลย
	case <-time.After(2 * time.Second):
		t.Fatal("no chunk from upstream")
	}
	cancel()

	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("ChatStream still blocked on send after ctx was cancelled (goroutine leak)")
	}
}
