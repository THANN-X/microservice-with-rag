package mongo

// เทสต์กับ MongoDB จริง: เหตุผลยกเลิกที่ลูกค้าเห็นต้องเป็นเหตุผลแรก
//
// รัน: ตั้ง ORDER_HISTORY_SERVICE_TEST_MONGO_URI แล้ว go test ./...  (สร้างฐานข้อมูลชั่วคราวเองและลบทิ้งตอนจบ)
// ไม่ได้ตั้ง → skip (CI ไม่มี MongoDB)

import (
	"context"
	"fmt"
	"order_history_service/internal/core/domain"
	repo "order_history_service/internal/core/port/repo"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const testOrderID = "order-1"

// newTestHistory สร้าง order PENDING ไว้ 1 ใบ
func newTestHistory(t *testing.T) (repo.OrderHistoryWriteRepository, repo.OrderHistoryReadRepository) {
	t.Helper()
	uri := os.Getenv("ORDER_HISTORY_SERVICE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("ORDER_HISTORY_SERVICE_TEST_MONGO_URI not set")
	}
	ctx := context.Background()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri).SetServerSelectionTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	db := client.Database(fmt.Sprintf("order_history_test_%d", time.Now().UnixNano()))
	t.Cleanup(func() {
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})

	write, read := NewOrderHistoryRepository(db)
	if err := write.Upsert(ctx, &domain.OrderHistory{OrderID: testOrderID, Status: "PENDING", CreatedAt: time.Now()}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	return write, read
}

// ลูกค้ายกเลิกตอน PENDING แล้วผลจอง stock สำเร็จตามมาทีหลัง → order_service ส่ง ORDER_CANCELLED
// อีกใบเพื่อคืน stock ซึ่งเคยเขียนทับเหตุผลที่ลูกค้าพิมพ์ไว้
func TestMarkCancelled_KeepsTheFirstReason(t *testing.T) {
	write, read := newTestHistory(t)
	ctx := context.Background()

	for _, reason := range []string{"สั่งผิดสี", "late cancellation"} {
		if err := write.MarkCancelled(ctx, testOrderID, reason); err != nil {
			t.Fatalf("MarkCancelled(%q): %v", reason, err)
		}
	}

	got, err := read.FindByOrderID(ctx, testOrderID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "CANCELLED" || got.CancelReason != "สั่งผิดสี" {
		t.Errorf("status=%s reason=%q, want CANCELLED / สั่งผิดสี", got.Status, got.CancelReason)
	}
}

// ต้องยัง error เพื่อให้ consumer retry หรือส่งเข้า DLQ ไม่ใช่เงียบหายไป
func TestMarkCancelled_UnknownOrderIsAnError(t *testing.T) {
	write, _ := newTestHistory(t)
	if err := write.MarkCancelled(context.Background(), "no-such-order", "x"); err == nil {
		t.Error("want an error for an order that is not in history")
	}
}
