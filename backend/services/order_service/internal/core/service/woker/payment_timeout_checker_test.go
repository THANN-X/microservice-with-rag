package worker

import (
	"context"
	"errors"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	repo "order_service/internal/core/port/repo"
	"testing"
	"time"
)

// ─── fakes ────────────────────────────────────────────────────────────────────

// fakeExpiredOrderRepo จำลอง order table สำหรับ PaymentTimeoutChecker
// embed interface ไว้ให้ method ที่ checker ไม่ได้ใช้ (เรียกแล้ว panic = เผลอไปใช้)
type fakeExpiredOrderRepo struct {
	repo.OrderCommandRepository

	current map[string]*domain.Order
	inTx    bool

	written map[string]domain.OrderStatus // status ที่ checker เขียนลง "DB" สำเร็จ
	events  map[string][]string
}

func newFakeExpiredOrderRepo(orders ...*domain.Order) *fakeExpiredOrderRepo {
	f := &fakeExpiredOrderRepo{
		current: map[string]*domain.Order{},
		written: map[string]domain.OrderStatus{},
		events:  map[string][]string{},
	}
	for _, o := range orders {
		f.current[o.ID] = o
	}
	return f
}

func (f *fakeExpiredOrderRepo) RunInTx(ctx context.Context, fn func(context.Context) error) error {
	f.inTx = true
	defer func() { f.inTx = false }()
	return fn(ctx)
}

func (f *fakeExpiredOrderRepo) FindExpiredPaymentOrders(context.Context, time.Duration) ([]*domain.Order, error) {
	var out []*domain.Order
	for _, o := range f.current {
		if o.Status == domain.OrderStatusAwaitingPayment {
			copied := *o
			out = append(out, &copied)
		}
	}
	return out, nil
}

func (f *fakeExpiredOrderRepo) GetOrderByIDForUpdate(_ context.Context, id string) (*domain.Order, error) {
	o, ok := f.current[id]
	if !ok {
		return nil, domain.ErrOrderNotFound
	}
	copied := *o
	return &copied, nil
}

func (f *fakeExpiredOrderRepo) UpdateOrderStatus(_ context.Context, id string, to domain.OrderStatus) error {
	f.written[id] = to
	f.current[id].Status = to
	return nil
}

func (f *fakeExpiredOrderRepo) SaveDomainEvents(_ context.Context, o *domain.Order) error {
	for _, evt := range o.PopDomainEvents() {
		f.events[o.ID] = append(f.events[o.ID], evt.EventName())
	}
	return nil
}

type fakePaymentRepo struct {
	repo.PaymentRepository
	byOrder map[string]*domain.Payment
}

func (f *fakePaymentRepo) FindByOrderID(_ context.Context, orderID string) (*domain.Payment, error) {
	p, ok := f.byOrder[orderID]
	if !ok {
		return nil, domain.ErrPaymentNotFound
	}
	copied := *p
	return &copied, nil
}

func (f *fakePaymentRepo) FindByGatewayChargeID(_ context.Context, chargeID string) (*domain.Payment, error) {
	for _, p := range f.byOrder {
		if p.GatewayChargeID == chargeID {
			copied := *p
			return &copied, nil
		}
	}
	return nil, domain.ErrPaymentNotFound
}

func (f *fakePaymentRepo) UpdateStatus(_ context.Context, p *domain.Payment) error {
	copied := *p
	f.byOrder[p.OrderID] = &copied
	return nil
}

// fakeGateway ตอบสถานะ charge ตามที่ test ตั้งไว้ และจดว่าถูกสั่ง cancel charge ไหนบ้าง
type fakeGateway struct {
	gateway.PaymentGateway

	status    map[string]gateway.ChargeStatus
	statusErr error
	cancelErr error
	onStatus  func() // สิ่งที่เกิดขึ้นระหว่างที่ checker ถาม gateway
	orders    *fakeExpiredOrderRepo

	statusCalls []string
	cancelled   []string
}

func (g *fakeGateway) GetChargeStatus(_ context.Context, chargeID string) (gateway.ChargeStatus, error) {
	if g.orders.inTx {
		panic("gateway called inside a DB transaction")
	}
	g.statusCalls = append(g.statusCalls, chargeID)
	if g.onStatus != nil {
		g.onStatus()
	}
	if g.statusErr != nil {
		return "", g.statusErr
	}
	return g.status[chargeID], nil
}

func (g *fakeGateway) CancelCharge(_ context.Context, chargeID string) error {
	if g.cancelErr != nil {
		return g.cancelErr
	}
	g.cancelled = append(g.cancelled, chargeID)
	return nil
}

// ─── helpers ──────────────────────────────────────────────────────────────────

const (
	testOrderID  = "order-123"
	testChargeID = "pi_test_123"
)

func awaitingOrder() *domain.Order {
	return &domain.Order{ID: testOrderID, CustomerID: 42, TotalAmount: 1500, Status: domain.OrderStatusAwaitingPayment}
}

func pendingPayment() *domain.Payment {
	return &domain.Payment{
		ID: "pay-1", OrderID: testOrderID, CustomerID: 42, Amount: 1500, Currency: "THB",
		Status: domain.PaymentStatusPending, Gateway: "STRIPE", GatewayChargeID: testChargeID,
	}
}

type paymentTimeoutFixture struct {
	orders   *fakeExpiredOrderRepo
	payments *fakePaymentRepo
	gw       *fakeGateway
	checker  *PaymentTimeoutChecker
}

func newPaymentTimeoutFixture(status gateway.ChargeStatus) *paymentTimeoutFixture {
	f := &paymentTimeoutFixture{
		orders:   newFakeExpiredOrderRepo(awaitingOrder()),
		payments: &fakePaymentRepo{byOrder: map[string]*domain.Payment{testOrderID: pendingPayment()}},
		gw:       &fakeGateway{status: map[string]gateway.ChargeStatus{testChargeID: status}},
	}
	f.gw.orders = f.orders
	f.checker = NewPaymentTimeoutChecker(f.orders, f.payments, f.gw, 30*time.Minute)
	return f
}

func (f *paymentTimeoutFixture) orderStatus() domain.OrderStatus {
	return f.orders.current[testOrderID].Status
}

func (f *paymentTimeoutFixture) paymentStatus() domain.PaymentStatus {
	return f.payments.byOrder[testOrderID].Status
}

// ─── tests ────────────────────────────────────────────────────────────────────

// ลูกค้าจ่ายสำเร็จที่ Stripe แต่ webhook ไม่มา → ต้องไม่ cancel แต่ปิดเป็น PAID
//
//	ก่อน: order AWAITING_PAYMENT, payment PENDING (pi_test_123), Stripe = succeeded
//	หลัง: order PAID, payment SUCCESS, event [ORDER_PAID], ไม่มีการ cancel charge
func TestPaymentTimeout_SucceededAtGateway_ReconcilesToPaid(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusSucceeded)

	f.checker.checkExpired(context.Background())

	if got := f.orderStatus(); got != domain.OrderStatusPaid {
		t.Errorf("order status %s, want PAID", got)
	}
	if got := f.paymentStatus(); got != domain.PaymentStatusSuccess {
		t.Errorf("payment status %s, want SUCCESS", got)
	}
	if want := []string{"ORDER_PAID"}; !equal(f.orders.events[testOrderID], want) {
		t.Errorf("events %v, want %v", f.orders.events[testOrderID], want)
	}
	if len(f.gw.cancelled) != 0 {
		t.Errorf("cancelled charges %v, want none for a paid order", f.gw.cancelled)
	}
}

// ลูกค้ายังไม่จ่าย → cancel PaymentIntent ที่ Stripe ก่อน (client_secret เดิมใช้ไม่ได้อีก) แล้ว cancel order
//
//	ก่อน: order AWAITING_PAYMENT, payment PENDING, Stripe = requires_payment_method (OPEN)
//	หลัง: CancelCharge(pi_test_123), order CANCELLED, payment FAILED, event [ORDER_CANCELLED]
func TestPaymentTimeout_OpenAtGateway_CancelsChargeThenOrder(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusOpen)

	f.checker.checkExpired(context.Background())

	if want := []string{testChargeID}; !equal(f.gw.cancelled, want) {
		t.Errorf("cancelled charges %v, want %v", f.gw.cancelled, want)
	}
	if got := f.orderStatus(); got != domain.OrderStatusCancelled {
		t.Errorf("order status %s, want CANCELLED", got)
	}
	if got := f.paymentStatus(); got != domain.PaymentStatusFailed {
		t.Errorf("payment status %s, want FAILED", got)
	}
	if want := []string{"ORDER_CANCELLED"}; !equal(f.orders.events[testOrderID], want) {
		t.Errorf("events %v, want %v", f.orders.events[testOrderID], want)
	}
}

// บัตรถูกปฏิเสธแล้วลูกค้าหายไป → order ไม่ถูกยกเลิกตอนบัตรไม่ผ่าน ตรงนี้จึงเป็นที่เดียวที่คืน stock ให้
func TestPaymentTimeout_DeclinedAndNeverRetried_CancelsOrder(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusOpen)
	f.payments.byOrder[testOrderID].MarkFailed("gateway reported failure")

	f.checker.checkExpired(context.Background())

	if want := []string{testChargeID}; !equal(f.gw.cancelled, want) {
		t.Errorf("cancelled charges %v, want %v", f.gw.cancelled, want)
	}
	if got := f.orderStatus(); got != domain.OrderStatusCancelled {
		t.Errorf("order status %s, want CANCELLED", got)
	}
	if want := []string{"ORDER_CANCELLED"}; !equal(f.orders.events[testOrderID], want) {
		t.Errorf("events %v, want %v", f.orders.events[testOrderID], want)
	}
	if got := f.payments.byOrder[testOrderID].FailedReason; got != "gateway reported failure" {
		t.Errorf("failed reason %q, want the decline kept", got)
	}
}

// ถาม Stripe ไม่ได้ (network/5xx) → ไม่รู้ว่าเงินเข้าหรือยัง ต้องไม่แตะ order
// รอบถัดไป Stripe กลับมา → order ถูกหยิบมาทำอีกครั้งและจบตามสถานะจริง
func TestPaymentTimeout_GatewayError_LeavesOrderAndRetriesNextTick(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusOpen)
	f.gw.statusErr = errors.New("stripe: 503 service unavailable")

	f.checker.checkExpired(context.Background())

	if got := f.orderStatus(); got != domain.OrderStatusAwaitingPayment {
		t.Fatalf("order status %s after gateway error, want AWAITING_PAYMENT", got)
	}
	if got := f.paymentStatus(); got != domain.PaymentStatusPending {
		t.Errorf("payment status %s after gateway error, want PENDING", got)
	}
	if len(f.orders.written) != 0 || len(f.orders.events) != 0 || len(f.gw.cancelled) != 0 {
		t.Fatalf("written=%v events=%v cancelled=%v, want nothing touched", f.orders.written, f.orders.events, f.gw.cancelled)
	}

	// tick ถัดไป: gateway กลับมาแล้ว
	f.gw.statusErr = nil
	f.checker.checkExpired(context.Background())

	if want := []string{testChargeID, testChargeID}; !equal(f.gw.statusCalls, want) {
		t.Errorf("status calls %v, want the order checked again on the next tick", f.gw.statusCalls)
	}
	if got := f.orderStatus(); got != domain.OrderStatusCancelled {
		t.Errorf("order status %s on retry, want CANCELLED", got)
	}
}

// ลูกค้าจ่ายสำเร็จพอดีระหว่าง GetChargeStatus กับ CancelCharge → Stripe ปฏิเสธ cancel
// ต้องไม่ cancel order (ไม่งั้นโดนตัดเงินแต่ order ยกเลิก) รอบหน้าจะเห็น succeeded แล้ว reconcile
func TestPaymentTimeout_CancelChargeFails_LeavesOrder(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusOpen)
	f.gw.cancelErr = errors.New("stripe cancel payment intent failed [payment_intent_unexpected_state]")

	f.checker.checkExpired(context.Background())

	if got := f.orderStatus(); got != domain.OrderStatusAwaitingPayment {
		t.Errorf("order status %s, want AWAITING_PAYMENT when the charge could not be cancelled", got)
	}
	if len(f.orders.events) != 0 {
		t.Errorf("events %v, want none", f.orders.events)
	}
}

// Stripe ยังประมวลผลอยู่ → ยังไม่รู้ผล ห้ามตัดสินใจ
func TestPaymentTimeout_Processing_LeavesOrder(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusProcessing)

	f.checker.checkExpired(context.Background())

	if got := f.orderStatus(); got != domain.OrderStatusAwaitingPayment {
		t.Errorf("order status %s, want AWAITING_PAYMENT while processing", got)
	}
	if len(f.gw.cancelled) != 0 {
		t.Errorf("cancelled charges %v, want none", f.gw.cancelled)
	}
}

// PaymentIntent ถูก cancel ที่ Stripe ไปแล้ว (รอบก่อน cancel สำเร็จแต่ DB ล้ม) → cancel order อย่างเดียว
func TestPaymentTimeout_AlreadyCanceledAtGateway_CancelsOrderOnly(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusCanceled)

	f.checker.checkExpired(context.Background())

	if len(f.gw.cancelled) != 0 {
		t.Errorf("cancelled charges %v, want no second cancel", f.gw.cancelled)
	}
	if got := f.orderStatus(); got != domain.OrderStatusCancelled {
		t.Errorf("order status %s, want CANCELLED", got)
	}
}

// ไม่มี payment record (Charge ล้มก่อนสร้าง) → ไม่มีอะไรให้ถาม gateway cancel ได้เลย
func TestPaymentTimeout_NoPayment_CancelsWithoutGateway(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusOpen)
	delete(f.payments.byOrder, testOrderID)

	f.checker.checkExpired(context.Background())

	if len(f.gw.statusCalls) != 0 {
		t.Errorf("status calls %v, want none without a charge", f.gw.statusCalls)
	}
	if got := f.orderStatus(); got != domain.OrderStatusCancelled {
		t.Errorf("order status %s, want CANCELLED", got)
	}
}

// webhook ทำเสร็จระหว่างที่ checker ถาม gateway → ต้องไม่ส่ง ORDER_PAID ซ้ำ
func TestPaymentTimeout_WebhookFinishedFirst_NoDuplicateEvent(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusSucceeded)
	f.gw.onStatus = func() {
		f.orders.current[testOrderID].Status = domain.OrderStatusPaid
		f.payments.byOrder[testOrderID].MarkSuccess(testChargeID)
	}

	f.checker.checkExpired(context.Background())

	if len(f.orders.written) != 0 || len(f.orders.events) != 0 {
		t.Errorf("written=%v events=%v, want nothing after the webhook handled it", f.orders.written, f.orders.events)
	}
}

// ลูกค้ายกเลิกระหว่างที่ checker ถาม gateway แต่เงินเข้าไปแล้ว และ webhook ไม่มา
// ถ้าไม่จดตรงนี้ ไม่มีใครมาเจอเงินก้อนนี้อีก (checker หยิบเฉพาะ AWAITING_PAYMENT)
func TestPaymentTimeout_SucceededButCustomerCancelled_RequestsRefund(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusSucceeded)
	f.gw.onStatus = func() { f.orders.current[testOrderID].Status = domain.OrderStatusCancelled }

	f.checker.checkExpired(context.Background())

	if got := f.orderStatus(); got != domain.OrderStatusCancelled {
		t.Errorf("order status %s, want CANCELLED kept", got)
	}
	if got := f.paymentStatus(); got != domain.PaymentStatusRefundPending {
		t.Errorf("payment status %s, want REFUND_PENDING", got)
	}
}

// เหมือนข้างบน แต่ webhook มาทันและคืนเงินเสร็จไปแล้ว → ห้ามย้อน REFUNDED กลับเป็น REFUND_PENDING
func TestPaymentTimeout_AlreadyRefunded_DoesNotRefundAgain(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusSucceeded)
	f.gw.onStatus = func() {
		f.orders.current[testOrderID].Status = domain.OrderStatusCancelled
		f.payments.byOrder[testOrderID].MarkRefunded()
	}

	f.checker.checkExpired(context.Background())

	if got := f.paymentStatus(); got != domain.PaymentStatusRefunded {
		t.Errorf("payment status %s, want REFUNDED kept", got)
	}
}

// ลูกค้ากดขอ QR ใหม่ระหว่างที่ checker ปิดตัวเก่า → ตัวใหม่ยังจ่ายได้ ห้ามยกเลิก order รอบนี้
// รอบถัดไปถาม gateway ด้วยตัวใหม่แล้วค่อยปิด
func TestPaymentTimeout_NewChargeIssuedMeanwhile_WaitsForNextTick(t *testing.T) {
	f := newPaymentTimeoutFixture(gateway.ChargeStatusOpen)
	f.gw.status["pi_new"] = gateway.ChargeStatusOpen
	f.gw.onStatus = func() { f.payments.byOrder[testOrderID].GatewayChargeID = "pi_new" }

	f.checker.checkExpired(context.Background())
	if got := f.orderStatus(); got != domain.OrderStatusAwaitingPayment {
		t.Fatalf("order status %s, want AWAITING_PAYMENT while the new QR is still payable", got)
	}

	f.checker.checkExpired(context.Background())
	if want := []string{testChargeID, "pi_new"}; !equal(f.gw.cancelled, want) {
		t.Errorf("cancelled charges %v, want %v", f.gw.cancelled, want)
	}
	if got := f.orderStatus(); got != domain.OrderStatusCancelled {
		t.Errorf("order status %s, want CANCELLED", got)
	}
}
