package worker

// เทสต์ order ที่ค้าง CONFIRMED กับ Postgres จริง: query หา order ค้าง, row lock และการชนกับลูกค้าที่กดจ่ายพอดี
//
// WHY สร้าง schema ใหม่ทุกครั้ง?
//   - checker ยกเลิก "ทุก" order ที่ค้างใน DB → ถ้ารันบน schema จริงจะไปยกเลิก order ของคนอื่น
//   - go test รันหลาย package พร้อมกันบน DB เดียวกัน ข้อมูลต้องไม่ปนกัน
//
// รัน: ORDER_SERVICE_TEST_DSN=... go test ./internal/core/service/woker/
// ไม่ได้ตั้ง → skip (CI ไม่มี Postgres)

import (
	"context"
	"database"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	repository "order_service/internal/adapter/repository/postgres"
	"order_service/internal/adapter/repository/postgres/entity"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	repo "order_service/internal/core/port/repo"

	dto "order_service/internal/core/port/service/dto"
	"order_service/internal/core/service/command"

	"gorm.io/gorm"
)

type pgFixture struct {
	t        *testing.T
	db       *gorm.DB
	orders   repo.OrderCommandRepository
	payments repo.PaymentRepository
}

func newPgFixture(t *testing.T) *pgFixture {
	t.Helper()
	dsn := os.Getenv("ORDER_SERVICE_TEST_DSN")
	if dsn == "" {
		t.Skip("ORDER_SERVICE_TEST_DSN not set")
	}
	admin, err := database.ConnectPostgres(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	schema := fmt.Sprintf("unpaid_test_%d", time.Now().UnixNano())
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("create schema: %v", err)
	}

	sep := " "
	if strings.Contains(dsn, "://") {
		sep = "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
	}
	db, err := database.ConnectPostgres(dsn + sep + "search_path=" + schema)
	if err != nil {
		t.Fatalf("connect to test schema: %v", err)
	}
	t.Cleanup(func() {
		admin.Exec("DROP SCHEMA " + schema + " CASCADE")
		for _, g := range []*gorm.DB{db, admin} {
			if sqlDB, err := g.DB(); err == nil {
				sqlDB.Close()
			}
		}
	})
	if err := db.AutoMigrate(&entity.OrderEntity{}, &entity.OrderItemEntity{}, &entity.PaymentEntity{}, &entity.OutboxEventEntity{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	orders, _ := repository.NewOrderRepository(db)
	return &pgFixture{t: t, db: db, orders: orders, payments: repository.NewPaymentRepository(db)}
}

// addOrder สร้าง order แล้วย้อนเวลา created_at / updated_at ตามที่กำหนด
func (f *pgFixture) addOrder(status domain.OrderStatus, createdAgo, updatedAgo time.Duration) string {
	f.t.Helper()
	order, err := domain.NewOrder(42,
		[]domain.OrderItem{{VariantID: 7, Quantity: 2, UnitPrice: 750}},
		domain.ShippingAddress{FullName: "unpaid test", Phone: "0", AddressLine: "-", SubDistrict: "-", District: "-", Province: "-", PostalCode: "0"},
		"")
	if err != nil {
		f.t.Fatal(err)
	}
	order.Status = status
	if err := f.orders.CreateOrder(context.Background(), order); err != nil {
		f.t.Fatalf("create order: %v", err)
	}
	now := time.Now()
	if err := f.db.Model(&entity.OrderEntity{}).Where("id = ?", order.ID).
		UpdateColumns(map[string]any{"created_at": now.Add(-createdAgo), "updated_at": now.Add(-updatedAgo)}).Error; err != nil {
		f.t.Fatal(err)
	}
	return order.ID
}

func (f *pgFixture) status(id string) domain.OrderStatus {
	f.t.Helper()
	o, err := f.orders.GetOrderByID(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return o.Status
}

func (f *pgFixture) events(id string) []entity.OutboxEventEntity {
	f.t.Helper()
	var evts []entity.OutboxEventEntity
	if err := f.db.Where("aggregate_id = ?", id).Order("created_at").Find(&evts).Error; err != nil {
		f.t.Fatal(err)
	}
	return evts
}

// จอง stock ไว้แล้วไม่กดจ่ายเลย 3 วัน → worker ทุกตัวรันแล้วต้องมีตัวใดตัวหนึ่งยกเลิกและคืน stock
func TestUnpaidOrder_Postgres_StockIsReleased(t *testing.T) {
	f := newPgFixture(t)
	id := f.addOrder(domain.OrderStatusConfirmed, 72*time.Hour, 72*time.Hour)

	NewReservationTimeoutChecker(f.orders, 15*time.Minute).checkStale(context.Background())
	NewPaymentTimeoutChecker(f.orders, f.payments, nil, 30*time.Minute).checkExpired(context.Background())

	if got := f.status(id); got != domain.OrderStatusCancelled {
		t.Errorf("order status after 3 days without paying = %s, want CANCELLED", got)
	}
	evts := f.events(id)
	if len(evts) != 1 || evts[0].EventType != "ORDER_CANCELLED" {
		t.Fatalf("outbox has %d events %v, want one ORDER_CANCELLED so product_service releases the stock", len(evts), evts)
	}
	// product_service คืน stock ตาม items ใน event → ถ้าว่างจะเท่ากับไม่ได้คืนอะไรเลย
	// reason ถูกแสดงเป็นเหตุผลที่ยกเลิก (order_history.cancel_reason) → ต้องเป็นข้อความที่คนอ่านรู้เรื่อง
	for _, want := range []string{`"variant_id": 7`, `"quantity": 2`, "ไม่ได้ชำระเงินภายในเวลาที่กำหนด"} {
		if !strings.Contains(evts[0].Payload, want) {
			t.Errorf("event payload %s, want it to contain %s", evts[0].Payload, want)
		}
	}
}

func TestUnpaidOrder_Postgres_QueryPicksOnlyExpired(t *testing.T) {
	f := newPgFixture(t)
	ctx := context.Background()
	const timeout = 30 * time.Minute

	older := f.addOrder(domain.OrderStatusConfirmed, 3*time.Hour, 3*time.Hour)
	old := f.addOrder(domain.OrderStatusConfirmed, 31*time.Minute, 31*time.Minute)
	f.addOrder(domain.OrderStatusConfirmed, 29*time.Minute, 29*time.Minute)
	// สั่งนานแล้วแต่เพิ่งจอง stock ได้ (product_service เพิ่งกลับมา) → ลูกค้าเพิ่งเริ่มจ่ายได้ ห้ามตัดสิทธิ์
	f.addOrder(domain.OrderStatusConfirmed, 2*time.Hour, time.Minute)
	for _, s := range []domain.OrderStatus{domain.OrderStatusPending, domain.OrderStatusAwaitingPayment, domain.OrderStatusPaid, domain.OrderStatusCancelled} {
		f.addOrder(s, 3*time.Hour, 3*time.Hour)
	}

	find := func(limit int) []string {
		t.Helper()
		found, err := f.orders.FindUnpaidConfirmedOrders(ctx, timeout, limit)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(found))
		for i, o := range found {
			ids[i] = o.ID
		}
		return ids
	}
	if got, want := find(100), []string{older, old}; !equal(got, want) {
		t.Errorf("found %v, want %v (oldest first)", got, want)
	}
	if got, want := find(1), []string{older}; !equal(got, want) {
		t.Errorf("limit 1 found %v, want %v", got, want)
	}
}

// จังหวะที่ลูกค้าเริ่มจ่ายต้องได้เวลารอจ่ายรอบใหม่ ส่วนการกดจ่ายที่ล้มเหลวต้องไม่ต่อเวลาจอง stock
func TestUnpaidOrder_Postgres_WhichActionsRestartTheClock(t *testing.T) {
	f := newPgFixture(t)
	ctx := context.Background()
	gw := newPgGateway("PENDING")
	svc := command.NewOrderCommandService(f.orders, nil, f.payments, gw, nil)
	id := f.addOrder(domain.OrderStatusConfirmed, 29*time.Minute, 29*time.Minute)
	age := func() time.Duration {
		t.Helper()
		o, err := f.orders.GetOrderByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return time.Since(o.UpdatedAt)
	}

	gw.chargeErr = fmt.Errorf("stripe: 503")
	if _, err := svc.ProcessPayment(ctx, id, 42, &dto.ProcessPaymentReq{PaymentMethod: "PROMPTPAY"}); err == nil {
		t.Fatal("ProcessPayment succeeded, want the gateway error")
	}
	if got := age(); f.status(id) != domain.OrderStatusConfirmed || got < 28*time.Minute {
		t.Errorf("after a failed attempt: %s, age %s, want CONFIRMED and the old clock", f.status(id), got)
	}

	gw.chargeErr = nil
	if _, err := svc.ProcessPayment(ctx, id, 42, &dto.ProcessPaymentReq{PaymentMethod: "PROMPTPAY"}); err != nil {
		t.Fatal(err)
	}
	if got := age(); f.status(id) != domain.OrderStatusAwaitingPayment || got > time.Minute {
		t.Errorf("after the QR was issued: %s, age %s, want AWAITING_PAYMENT and a new clock", f.status(id), got)
	}
}

// pgGateway จำ charge ทุกตัวที่ออก: ยังจ่ายได้ (open) / ตัดเงินแล้ว (paid) / คืนเงินแล้ว
type pgGateway struct {
	gateway.PaymentGateway
	result    string // Status ที่ Charge ตอบ
	chargeErr error

	mu    sync.Mutex
	n     int
	state map[string]string
}

func newPgGateway(result string) *pgGateway {
	return &pgGateway{result: result, state: map[string]string{}}
}

func (g *pgGateway) Name() string { return "FAKE" }

func (g *pgGateway) Charge(context.Context, *gateway.ChargeRequest) (*gateway.ChargeResponse, error) {
	if g.chargeErr != nil {
		return nil, g.chargeErr
	}
	time.Sleep(3 * time.Millisecond) // gateway จริงใช้เวลา → เปิดช่องให้ checker แทรกระหว่างรอ
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	id := fmt.Sprintf("ch_%d", g.n)
	g.state[id] = "open"
	if g.result == "SUCCESS" {
		g.state[id] = "paid"
	}
	return &gateway.ChargeResponse{ChargeID: id, Status: g.result}, nil
}

func (g *pgGateway) GetChargeStatus(_ context.Context, id string) (gateway.ChargeStatus, error) {
	switch g.get(id) {
	case "open":
		return gateway.ChargeStatusOpen, nil
	case "paid":
		return gateway.ChargeStatusSucceeded, nil
	}
	return gateway.ChargeStatusCanceled, nil
}

func (g *pgGateway) CancelCharge(_ context.Context, id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state[id] = "cancelled"
	return nil
}

func (g *pgGateway) get(id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state[id]
}

// ลูกค้ากดจ่ายพอดีกับที่ checker (สองตัว = สอง instance) กำลังยกเลิก order เดียวกัน
// ใครชนะก็ได้ แต่ห้ามจบแบบครึ่งๆ: ยกเลิกแล้วแต่ QR ยังจ่ายได้ / ตัดเงินแล้วแต่ไม่มีใครคืน / คืน stock สองรอบ
func TestUnpaidOrder_Postgres_RacesWithPayment(t *testing.T) {
	for _, result := range []string{"PENDING", "SUCCESS"} { // Stripe ตอบ PENDING, stub ตัดเงินทันที
		t.Run("gateway answers "+result, func(t *testing.T) {
			f := newPgFixture(t)
			ctx := context.Background()
			gw := newPgGateway(result)
			svc := command.NewOrderCommandService(f.orders, nil, f.payments, gw, nil)

			const rounds = 60
			paid, cancelledBefore, cancelledDuring := 0, 0, 0
			for i := 0; i < rounds; i++ {
				id := f.addOrder(domain.OrderStatusConfirmed, time.Hour, time.Hour)

				start := make(chan struct{})
				var wg sync.WaitGroup
				var payErr error
				// ไล่จังหวะให้ชนได้ทั้งก่อน ระหว่าง และหลังจ่าย: -12ms (checker นำ) ถึง +45ms (ลูกค้านำ)
				offset := time.Duration(i%20-4) * 3 * time.Millisecond
				for w := 0; w < 2; w++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						time.Sleep(max(offset, 0))
						NewPaymentTimeoutChecker(f.orders, f.payments, gw, 30*time.Minute).checkExpired(ctx)
					}()
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					time.Sleep(max(-offset, 0))
					_, payErr = svc.ProcessPayment(ctx, id, 42, &dto.ProcessPaymentReq{PaymentMethod: "PROMPTPAY"})
				}()
				close(start)
				wg.Wait()

				status := f.status(id)
				payment, err := f.payments.FindByOrderID(ctx, id)
				if err != nil {
					payment = nil // checker ชนะก่อนลูกค้าได้สร้าง payment
				}
				var cancels, others int
				for _, e := range f.events(id) {
					if e.EventType == "ORDER_CANCELLED" {
						cancels++
					} else {
						others++
					}
				}

				switch status {
				case domain.OrderStatusCancelled:
					if payErr == nil {
						t.Errorf("round %d: order was cancelled but the customer was told the payment started", i)
					}
					if cancels != 1 || others != 0 {
						t.Errorf("round %d: %d ORDER_CANCELLED and %d other events, want exactly 1 and 0", i, cancels, others)
					}
					if payment == nil {
						cancelledBefore++
						break
					}
					cancelledDuring++
					switch gw.get(payment.GatewayChargeID) {
					case "open":
						t.Errorf("round %d: order cancelled but charge %s can still be paid", i, payment.GatewayChargeID)
					case "paid":
						if payment.Status != domain.PaymentStatusRefundPending {
							t.Errorf("round %d: money taken for a cancelled order and payment is %s, want REFUND_PENDING", i, payment.Status)
						}
					}

				case domain.OrderStatusAwaitingPayment, domain.OrderStatusPaid:
					paid++
					if payErr != nil {
						t.Errorf("round %d: order is %s but the customer got %v", i, status, payErr)
					}
					if cancels != 0 {
						t.Errorf("round %d: stock released for an order that is %s", i, status)
					}
					if got := gw.get(payment.GatewayChargeID); got == "cancelled" {
						t.Errorf("round %d: the charge the customer just got was cancelled", i)
					}

				default:
					t.Errorf("round %d: order ended as %s", i, status)
				}
			}
			t.Logf("%d rounds: customer won %d, checker won before the payment started %d, checker won while waiting for the gateway %d",
				rounds, paid, cancelledBefore, cancelledDuring)
		})
	}
}
