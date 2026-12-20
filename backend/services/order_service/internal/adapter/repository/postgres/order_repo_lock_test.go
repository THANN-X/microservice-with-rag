package repository

// เทสต์กับ Postgres จริง: GetOrderByIDForUpdate ต้องทำให้ TX ที่สองรอจน TX แรก commit แล้วเห็นค่าล่าสุด
//
// WHY ต้องเทสต์กับ DB จริง? lock เป็นพฤติกรรมของ Postgres ล้วนๆ fake ใน service test พิสูจน์ไม่ได้
//
// รัน: ตั้ง ORDER_SERVICE_TEST_DSN ให้ชี้ order_db (เช่นของ compose ที่ localhost:5432) แล้ว go test ./...
// ไม่ได้ตั้ง → skip (CI ไม่มี Postgres)

import (
	"context"
	"database"
	"os"
	"testing"
	"time"

	"order_service/internal/adapter/repository/postgres/entity"
	"order_service/internal/core/domain"
)

func TestGetOrderByIDForUpdate_SecondTxWaitsAndSeesCommittedStatus(t *testing.T) {
	dsn := os.Getenv("ORDER_SERVICE_TEST_DSN")
	if dsn == "" {
		t.Skip("ORDER_SERVICE_TEST_DSN not set")
	}
	db, err := database.ConnectPostgres(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := db.AutoMigrate(&entity.OrderEntity{}, &entity.OrderItemEntity{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cmdRepo, _ := NewOrderRepository(db)
	ctx := context.Background()

	order, err := domain.NewOrder(999999,
		[]domain.OrderItem{{VariantID: 1, Quantity: 1, UnitPrice: 100}},
		domain.ShippingAddress{FullName: "lock test", Phone: "0", AddressLine: "-", SubDistrict: "-", District: "-", Province: "-", PostalCode: "0"},
		"order-row-lock-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdRepo.CreateOrder(ctx, order); err != nil {
		t.Fatalf("create order: %v", err)
	}
	t.Cleanup(func() { db.Delete(&entity.OrderEntity{}, "id = ?", order.ID) })

	const hold = 500 * time.Millisecond
	locked := make(chan struct{})
	firstDone := make(chan error, 1)

	// TX แรก (เช่น PaymentTimeoutChecker): lock → ถือไว้ครู่หนึ่ง → CANCELLED → commit
	go func() {
		firstDone <- cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
			if _, err := cmdRepo.GetOrderByIDForUpdate(txCtx, order.ID); err != nil {
				return err
			}
			close(locked)
			time.Sleep(hold)
			return cmdRepo.UpdateOrderStatus(txCtx, order.ID, domain.OrderStatusCancelled)
		})
	}()
	<-locked

	// อ่านแบบไม่ lock ระหว่างนี้: ไม่ต้องรอ แต่เห็นค่าเก่า — นี่คือสิ่งที่ทำให้เขียนทับกันได้ก่อนแก้
	start := time.Now()
	stale, err := cmdRepo.GetOrderByID(ctx, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited > hold/2 {
		t.Errorf("plain read waited %s, want no wait", waited)
	}
	if stale.Status != domain.OrderStatusPending {
		t.Errorf("plain read during the first TX saw %s, want the old PENDING", stale.Status)
	}

	// TX ที่สอง (เช่น webhook): ต้องรอ lock แล้วเห็น CANCELLED ที่ TX แรก commit
	start = time.Now()
	var seen domain.OrderStatus
	if err := cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		o, err := cmdRepo.GetOrderByIDForUpdate(txCtx, order.ID)
		if err != nil {
			return err
		}
		seen = o.Status
		// items โหลดแยกจาก query ที่ lock — ต้องยังมาครบ (Cancel/RequestStockRelease ใช้ทำ event)
		if len(o.Items) != 1 {
			t.Errorf("locked read returned %d items, want 1", len(o.Items))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waited := time.Since(start)

	if err := <-firstDone; err != nil {
		t.Fatalf("first TX: %v", err)
	}
	if waited < hold/2 {
		t.Errorf("second locked read returned after %s, want it to wait for the first TX (~%s)", waited, hold)
	}
	if seen != domain.OrderStatusCancelled {
		t.Errorf("second locked read saw %s, want CANCELLED committed by the first TX", seen)
	}
	t.Logf("second TX waited %s and saw %s", waited.Round(time.Millisecond), seen)
}
