package repository_test

// เทสต์ทั้งเส้นกับ Postgres จริง: service + repository + RefundWorker โดย gateway เป็นตัวปลอม
// พิสูจน์ว่าเมื่อ "ลูกค้ากดยกเลิก" กับ "webhook จ่ายสำเร็จ" ชนกันจริงๆ
// ไม่ว่าใครชนะ ผลต้องเหมือนกัน: order CANCELLED เงินถูกคืน และไม่มี ORDER_PAID ซ้ำ
//
// รัน: ORDER_SERVICE_TEST_DSN=... go test ./internal/adapter/repository/postgres/
// ไม่ได้ตั้ง → skip (CI ไม่มี Postgres)
// WARNING: RefundWorker หยิบทุก payment ที่เป็น REFUND_PENDING ใน DB → ใช้ DB เปล่าเท่านั้น ห้ามใช้ DB ที่มีข้อมูลจริง

import (
	"context"
	"database"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	repository "order_service/internal/adapter/repository/postgres"
	"order_service/internal/adapter/repository/postgres/entity"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	dto "order_service/internal/core/port/service/dto"
	"order_service/internal/core/service/command"
	worker "order_service/internal/core/service/woker"
)

type raceGateway struct {
	gateway.PaymentGateway
	mu      sync.Mutex
	refunds map[string]int
}

func (g *raceGateway) VerifyWebhook(chargeID string, _ []byte) (*gateway.WebhookEvent, error) {
	return &gateway.WebhookEvent{ChargeID: chargeID, Status: "SUCCESS"}, nil
}

func (g *raceGateway) Refund(_ context.Context, chargeID string, _ float64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refunds[chargeID]++
	return nil
}

func (g *raceGateway) count(chargeID string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refunds[chargeID]
}

func TestCancelRacesWebhook_AlwaysEndsCancelledAndRefunded(t *testing.T) {
	dsn := os.Getenv("ORDER_SERVICE_TEST_DSN")
	if dsn == "" {
		t.Skip("ORDER_SERVICE_TEST_DSN not set")
	}
	db, err := database.ConnectPostgres(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := db.AutoMigrate(&entity.OrderEntity{}, &entity.OrderItemEntity{}, &entity.PaymentEntity{}, &entity.OutboxEventEntity{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var busy int64
	if err := db.Model(&entity.PaymentEntity{}).Count(&busy).Error; err != nil {
		t.Fatal(err)
	}
	if busy != 0 {
		t.Skipf("payments table already has %d rows; this test only runs on an empty database", busy)
	}

	orders, _ := repository.NewOrderRepository(db)
	payments := repository.NewPaymentRepository(db)
	gw := &raceGateway{refunds: map[string]int{}}
	svc := command.NewOrderCommandService(orders, nil, payments, gw, nil)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	const rounds = 40
	var orderIDs []string
	t.Cleanup(func() {
		for _, id := range orderIDs {
			db.Delete(&entity.PaymentEntity{}, "order_id = ?", id)
			db.Delete(&entity.OutboxEventEntity{}, "aggregate_id = ?", id)
			db.Delete(&entity.OrderItemEntity{}, "order_id = ?", id)
			db.Delete(&entity.OrderEntity{}, "id = ?", id)
		}
	})

	for i := 0; i < rounds; i++ {
		order, err := domain.NewOrder(999999,
			[]domain.OrderItem{{VariantID: 1, Quantity: 1, UnitPrice: 100}},
			domain.ShippingAddress{FullName: "race test", Phone: "0", AddressLine: "-", SubDistrict: "-", District: "-", Province: "-", PostalCode: "0"},
			"payment-race-test")
		if err != nil {
			t.Fatal(err)
		}
		order.Status = domain.OrderStatusAwaitingPayment
		if err := orders.CreateOrder(ctx, order); err != nil {
			t.Fatalf("create order: %v", err)
		}
		orderIDs = append(orderIDs, order.ID)
		p := domain.NewPayment(order.ID, 999999, 100, "THB", "TEST", "PROMPTPAY")
		p.GatewayChargeID = fmt.Sprintf("pi_race_%d", i)
		if err := payments.Create(ctx, p); err != nil {
			t.Fatalf("create payment: %v", err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		run := func(name string, fn func() error) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if err := fn(); err != nil {
					t.Errorf("round %d %s: %v", i, name, err)
				}
			}()
		}
		webhook := func() error {
			return svc.HandlePaymentWebhook(ctx, &dto.PaymentWebhookReq{Signature: p.GatewayChargeID})
		}
		// webhook ต้อง query หา payment ก่อนถึงจะแย่ง lock → หน่วงการยกเลิกไล่ระดับ ให้ชนะได้ทั้งสองฝั่ง
		delay := time.Duration(i%8) * 500 * time.Microsecond
		run("cancel", func() error {
			time.Sleep(delay)
			return svc.CancelOrder(ctx, order.ID, 999999, "race")
		})
		run("webhook", webhook)
		run("duplicate webhook", webhook)
		close(start)
		wg.Wait()
	}

	// worker สองตัวพร้อมกัน = order_service สอง instance
	for i := 0; i < 2; i++ {
		go worker.NewRefundWorker(payments, gw, 50*time.Millisecond).Start(ctx)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		left, err := payments.FindRefundPending(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d payments still REFUND_PENDING", len(left))
		}
		time.Sleep(20 * time.Millisecond)
	}

	paidFirst := 0
	for i, id := range orderIDs {
		order, err := orders.GetOrderByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		p, err := payments.FindByOrderID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if order.Status != domain.OrderStatusCancelled || p.Status != domain.PaymentStatusRefunded {
			t.Errorf("round %d ended order=%s payment=%s, want CANCELLED and REFUNDED", i, order.Status, p.Status)
		}
		// สอง worker อาจสั่งพร้อมกันได้ (Stripe ตอบ charge_already_refunded ให้ตัวที่สอง) แต่ต้องไม่มีก้อนไหนตกหล่น
		if gw.count(p.GatewayChargeID) == 0 {
			t.Errorf("round %d: %s was marked REFUNDED without a refund at the gateway", i, p.GatewayChargeID)
		}
		var paidEvents int64
		if err := db.Model(&entity.OutboxEventEntity{}).Where("aggregate_id = ? AND event_type = ?", id, "ORDER_PAID").Count(&paidEvents).Error; err != nil {
			t.Fatal(err)
		}
		if paidEvents > 1 {
			t.Errorf("round %d: ORDER_PAID sent %d times", i, paidEvents)
		}
		if paidEvents == 1 {
			paidFirst++
		}
	}
	t.Logf("%d rounds: webhook won %d, cancel won %d", rounds, paidFirst, rounds-paidFirst)
}
