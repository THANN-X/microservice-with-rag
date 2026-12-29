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

type fakeRefundRepo struct {
	repo.PaymentRepository
	payments []*domain.Payment
	saveErr  error
}

func (f *fakeRefundRepo) FindRefundPending(context.Context) ([]*domain.Payment, error) {
	var out []*domain.Payment
	for _, p := range f.payments {
		if p.Status == domain.PaymentStatusRefundPending {
			copied := *p
			out = append(out, &copied)
		}
	}
	return out, nil
}

func (f *fakeRefundRepo) MarkRefundedIfPending(_ context.Context, id string) (bool, error) {
	if f.saveErr != nil {
		return false, f.saveErr
	}
	for _, p := range f.payments {
		if p.ID == id && p.Status == domain.PaymentStatusRefundPending {
			p.MarkRefunded()
			return true, nil
		}
	}
	return false, nil
}

type fakeRefundGateway struct {
	gateway.PaymentGateway
	fail    map[string]error
	calls   []string
	amounts []float64
}

func (g *fakeRefundGateway) Refund(_ context.Context, chargeID string, amount float64) error {
	g.calls = append(g.calls, chargeID)
	g.amounts = append(g.amounts, amount)
	return g.fail[chargeID]
}

func refundPendingPayment(id string) *domain.Payment {
	return &domain.Payment{ID: id, OrderID: "order-" + id, Amount: 1500, GatewayChargeID: "pi_" + id,
		Status: domain.PaymentStatusRefundPending, UpdatedAt: time.Now()}
}

func newRefundFixture(payments ...*domain.Payment) (*fakeRefundRepo, *fakeRefundGateway, *RefundWorker) {
	r := &fakeRefundRepo{payments: payments}
	g := &fakeRefundGateway{fail: map[string]error{}}
	return r, g, NewRefundWorker(r, g, time.Minute)
}

func TestRefundWorker_RefundsInFullOnce(t *testing.T) {
	r, g, w := newRefundFixture(refundPendingPayment("a"))

	w.refundPending(context.Background())
	w.refundPending(context.Background()) // รอบสองต้องไม่มีอะไรทำ

	if got := r.payments[0].Status; got != domain.PaymentStatusRefunded {
		t.Errorf("payment status %s, want REFUNDED", got)
	}
	if !equal(g.calls, []string{"pi_a"}) || g.amounts[0] != 0 {
		t.Errorf("refund calls %v amounts %v, want one full refund (amount 0)", g.calls, g.amounts)
	}
}

// gateway ล่ม → ค้าง REFUND_PENDING แล้วรอบหน้าสำเร็จ และตัวที่พังต้องไม่ขวางตัวอื่น
func TestRefundWorker_GatewayFails_RetriesNextTickWithoutBlockingOthers(t *testing.T) {
	r, g, w := newRefundFixture(refundPendingPayment("a"), refundPendingPayment("b"))
	g.fail["pi_a"] = errors.New("stripe: 503")

	w.refundPending(context.Background())
	if a, b := r.payments[0], r.payments[1]; a.Status != domain.PaymentStatusRefundPending || b.Status != domain.PaymentStatusRefunded {
		t.Fatalf("a=%s b=%s, want REFUND_PENDING and REFUNDED", a.Status, b.Status)
	}

	delete(g.fail, "pi_a")
	w.refundPending(context.Background())
	if got := r.payments[0].Status; got != domain.PaymentStatusRefunded {
		t.Errorf("a=%s after the gateway recovered, want REFUNDED", got)
	}
}

// คืนเงินที่ gateway แล้ว แต่ดับก่อนจดลง DB → รอบหน้าต้องสั่งซ้ำแล้วปิดได้
// (เงินไม่ออกสองรอบเพราะ contract ของ Refund — ดู TestStripeRefund_AlreadyRefundedIsSuccess ที่ยิง Stripe จริง)
func TestRefundWorker_CrashBetweenRefundAndSave_FinishesNextTick(t *testing.T) {
	r, g, w := newRefundFixture(refundPendingPayment("a"))
	r.saveErr = errors.New("connection reset")

	w.refundPending(context.Background())
	if got := r.payments[0].Status; got != domain.PaymentStatusRefundPending {
		t.Fatalf("payment status %s, want REFUND_PENDING because the save failed", got)
	}

	r.saveErr = nil
	w.refundPending(context.Background())
	if got := r.payments[0].Status; got != domain.PaymentStatusRefunded {
		t.Errorf("payment status %s, want REFUNDED", got)
	}
	if !equal(g.calls, []string{"pi_a", "pi_a"}) || g.amounts[1] != 0 {
		t.Errorf("calls %v amounts %v, want the same full refund sent again", g.calls, g.amounts)
	}
}

func TestRefundWorker_NoChargeID_DoesNotCallGateway(t *testing.T) {
	p := refundPendingPayment("a")
	p.GatewayChargeID = ""
	r, g, w := newRefundFixture(p)

	w.refundPending(context.Background())

	if len(g.calls) != 0 || r.payments[0].Status != domain.PaymentStatusRefundPending {
		t.Errorf("calls %v status %s, want no call and the payment left for a person to check", g.calls, r.payments[0].Status)
	}
}

type panicRefundGateway struct {
	*fakeRefundGateway
	panicOn string
}

func (g *panicRefundGateway) Refund(ctx context.Context, chargeID string, amount float64) error {
	if chargeID == g.panicOn {
		panic("nil response from gateway")
	}
	return g.fakeRefundGateway.Refund(ctx, chargeID, amount)
}

// รายการแรก panic → รายการถัดไปต้องยังได้คืนเงินในรอบเดียวกัน และรายการแรกยังค้างไว้ให้ลองใหม่
func TestRefundWorker_PanicDoesNotBlockOthers(t *testing.T) {
	r := &fakeRefundRepo{payments: []*domain.Payment{refundPendingPayment("a"), refundPendingPayment("b")}}
	g := &panicRefundGateway{fakeRefundGateway: &fakeRefundGateway{}, panicOn: "pi_a"}

	NewRefundWorker(r, g, time.Minute).refundPending(context.Background())

	if r.payments[0].Status != domain.PaymentStatusRefundPending || r.payments[1].Status != domain.PaymentStatusRefunded {
		t.Errorf("statuses = %s, %s; want REFUND_PENDING, REFUNDED", r.payments[0].Status, r.payments[1].Status)
	}
}
