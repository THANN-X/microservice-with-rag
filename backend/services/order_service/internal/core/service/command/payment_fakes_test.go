package command

import (
	"context"
	"fmt"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	repo "order_service/internal/core/port/repo"
	"testing"
)

// fake ในไฟล์นี้จำลอง DB + gateway ให้ใกล้ของจริงในสามเรื่องที่ payment flow พลาดได้:
//
//   - RunInTx ที่คืน error → ทุกอย่างที่เขียนใน TX นั้นหายไป (rollback)
//   - เรียก gateway ระหว่างอยู่ใน TX → test fail (ห้ามถือ lock ระหว่างรอ Stripe)
//   - มีคนอื่นแทรกระหว่างทาง → ใส่ hook onCharge / beforeLock ให้เปลี่ยน DB ตรงจังหวะนั้น
//
// embed interface ไว้ → method ที่ไม่ได้ทำ fake ถ้าถูกเรียกจะ panic
// ตั้งใจไม่ทำ GetOrderByID (แบบไม่ lock): payment flow ต้องอ่าน order ด้วย lock เท่านั้น

type fakeDB struct {
	order   domain.Order
	payment *domain.Payment
	events  []string
	inTx    bool

	beforeLock func() // TX อื่นที่ commit ระหว่างที่เรารอ lock (ทำงานครั้งเดียว)
}

type fakeOrderRepo struct {
	repo.OrderCommandRepository
	db *fakeDB
}

func (f *fakeOrderRepo) RunInTx(ctx context.Context, fn func(context.Context) error) error {
	// TX อื่น commit ก่อนเราได้ lock → ต้องอยู่นอก snapshot ไม่งั้น rollback ของเราจะลบของเขาไปด้วย
	if hook := f.db.beforeLock; hook != nil {
		f.db.beforeLock = nil
		hook()
	}
	before := *f.db
	if before.payment != nil {
		p := *before.payment
		before.payment = &p
	}
	f.db.inTx = true
	err := fn(ctx)
	if err != nil {
		*f.db = before
	}
	f.db.inTx = false
	return err
}

func (f *fakeOrderRepo) GetOrderByIDForUpdate(_ context.Context, id string) (*domain.Order, error) {
	if !f.db.inTx {
		panic("GetOrderByIDForUpdate outside RunInTx: the lock would be released at once")
	}
	if f.db.order.ID != id {
		return nil, domain.ErrOrderNotFound
	}
	o := f.db.order
	return &o, nil
}

func (f *fakeOrderRepo) UpdateOrderStatus(_ context.Context, _ string, status domain.OrderStatus) error {
	f.db.order.Status = status
	return nil
}

func (f *fakeOrderRepo) SaveDomainEvents(_ context.Context, o *domain.Order) error {
	for _, evt := range o.PopDomainEvents() {
		f.db.events = append(f.db.events, evt.EventName())
	}
	return nil
}

type fakePaymentRepo struct {
	repo.PaymentRepository
	db        *fakeDB
	updateErr error
}

func (f *fakePaymentRepo) Create(_ context.Context, p *domain.Payment) error {
	if f.db.payment != nil {
		panic("second payment created for the same order")
	}
	copied := *p
	f.db.payment = &copied
	return nil
}

func (f *fakePaymentRepo) FindByOrderID(_ context.Context, orderID string) (*domain.Payment, error) {
	if f.db.payment == nil || f.db.payment.OrderID != orderID {
		return nil, domain.ErrPaymentNotFound
	}
	copied := *f.db.payment
	return &copied, nil
}

func (f *fakePaymentRepo) FindByGatewayChargeID(_ context.Context, chargeID string) (*domain.Payment, error) {
	if f.db.payment == nil || f.db.payment.GatewayChargeID != chargeID {
		return nil, domain.ErrPaymentNotFound
	}
	copied := *f.db.payment
	return &copied, nil
}

func (f *fakePaymentRepo) UpdateStatus(_ context.Context, p *domain.Payment) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	copied := *p
	f.db.payment = &copied
	return nil
}

type fakeGateway struct {
	gateway.PaymentGateway
	t  *testing.T
	db *fakeDB

	event *gateway.WebhookEvent // VerifyWebhook คืนตัวนี้ (ถือว่า signature ผ่าน)

	chargeResult string // Status ที่ Charge ตอบ ("" = PENDING)
	chargeErr    error
	onCharge     func() // สิ่งที่เกิดขึ้นระหว่างรอ gateway ตอบ

	chargeStatus map[string]gateway.ChargeStatus
	statusErr    error
	cancelErr    error

	charges   []string // ChargeID ที่ออกให้ ตามลำดับ
	amounts   []float64
	cancelled []string
	refunds   []string
}

func (g *fakeGateway) Name() string { return "FAKE" }

func (g *fakeGateway) mustBeOutsideTx(call string) {
	if g.db.inTx {
		g.t.Errorf("gateway %s called inside a DB transaction: the order row stays locked while waiting for the network", call)
	}
}

func (g *fakeGateway) VerifyWebhook(string, []byte) (*gateway.WebhookEvent, error) {
	return g.event, nil
}

func (g *fakeGateway) Charge(_ context.Context, req *gateway.ChargeRequest) (*gateway.ChargeResponse, error) {
	g.mustBeOutsideTx("Charge")
	if g.onCharge != nil {
		g.onCharge()
	}
	if g.chargeErr != nil {
		return nil, g.chargeErr
	}
	id := fmt.Sprintf("pi_new_%d", len(g.charges)+1)
	g.charges = append(g.charges, id)
	g.amounts = append(g.amounts, req.Amount)
	status := g.chargeResult
	if status == "" {
		status = "PENDING"
	}
	return &gateway.ChargeResponse{ChargeID: id, Status: status, ClientSecret: id + "_secret"}, nil
}

func (g *fakeGateway) GetChargeStatus(_ context.Context, chargeID string) (gateway.ChargeStatus, error) {
	g.mustBeOutsideTx("GetChargeStatus")
	if g.statusErr != nil {
		return "", g.statusErr
	}
	return g.chargeStatus[chargeID], nil
}

func (g *fakeGateway) CancelCharge(_ context.Context, chargeID string) error {
	g.mustBeOutsideTx("CancelCharge")
	if g.cancelErr != nil {
		return g.cancelErr
	}
	g.cancelled = append(g.cancelled, chargeID)
	return nil
}

func (g *fakeGateway) Refund(_ context.Context, chargeID string, _ float64) error {
	g.mustBeOutsideTx("Refund")
	g.refunds = append(g.refunds, chargeID)
	return nil
}

// ─── fixture ──────────────────────────────────────────────────────────────────

const (
	testOrderID  = "order-123"
	testCustomer = uint(42)
	testChargeID = "pi_test_1"
)

type paymentFixture struct {
	t        *testing.T
	db       *fakeDB
	payments *fakePaymentRepo
	gw       *fakeGateway
	svc      *orderCommandService
}

// newPaymentFixture: paymentStatus "" = order ยังไม่เคยมี payment
func newPaymentFixture(t *testing.T, orderStatus domain.OrderStatus, paymentStatus domain.PaymentStatus) *paymentFixture {
	db := &fakeDB{order: domain.Order{
		ID: testOrderID, CustomerID: testCustomer, TotalAmount: 1500, Status: orderStatus,
		Items: []domain.OrderItem{{VariantID: 7, Quantity: 2}},
	}}
	if paymentStatus != "" {
		db.payment = &domain.Payment{
			ID: "pay-1", OrderID: testOrderID, CustomerID: testCustomer, Amount: 1500, Currency: "THB",
			Status: paymentStatus, GatewayChargeID: testChargeID,
		}
	}
	f := &paymentFixture{t: t, db: db, payments: &fakePaymentRepo{db: db}, gw: &fakeGateway{t: t, db: db}}
	f.svc = &orderCommandService{cmdRepo: &fakeOrderRepo{db: db}, paymentRepo: f.payments, paymentGateway: f.gw}
	return f
}

// want เช็คสถานะสุดท้ายใน "DB" ทั้งชุด
func (f *paymentFixture) want(order domain.OrderStatus, payment domain.PaymentStatus, events ...string) {
	f.t.Helper()
	if f.db.order.Status != order {
		f.t.Errorf("order status %s, want %s", f.db.order.Status, order)
	}
	if f.db.payment == nil {
		f.t.Errorf("no payment saved, want %s", payment)
	} else if f.db.payment.Status != payment {
		f.t.Errorf("payment status %s, want %s", f.db.payment.Status, payment)
	}
	if fmt.Sprint(f.db.events) != fmt.Sprint(events) {
		f.t.Errorf("events %v, want %v", f.db.events, events)
	}
}

func (f *paymentFixture) wantCancelledCharges(ids ...string) {
	f.t.Helper()
	if fmt.Sprint(f.gw.cancelled) != fmt.Sprint(ids) {
		f.t.Errorf("charges cancelled at the gateway %v, want %v", f.gw.cancelled, ids)
	}
}
