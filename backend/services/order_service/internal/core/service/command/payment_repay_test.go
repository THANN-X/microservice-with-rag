package command

import (
	"context"
	"errors"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	dto "order_service/internal/core/port/service/dto"
	"testing"
)

func (f *paymentFixture) pay() (*dto.PaymentRes, error) {
	return f.svc.ProcessPayment(context.Background(), testOrderID, testCustomer, &dto.ProcessPaymentReq{PaymentMethod: "PROMPTPAY"})
}

// order AWAITING_PAYMENT ที่ออก QR ไปแล้ว 1 ตัว (testChargeID) แล้วลูกค้ากดขอใหม่
func newRepayFixture(t *testing.T, oldCharge gateway.ChargeStatus) *paymentFixture {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	f.gw.chargeStatus = map[string]gateway.ChargeStatus{testChargeID: oldCharge}
	return f
}

// ─── จ่ายครั้งแรก ──────────────────────────────────────────────────────────────

func TestPay_FirstTime_WaitsForPayment(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusConfirmed, "")
	res, err := f.pay()
	if err != nil {
		t.Fatalf("ProcessPayment: %v", err)
	}
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending, "ORDER_AWAITING_PAYMENT")
	if f.db.payment.GatewayChargeID != "pi_new_1" || res.ClientSecret != "pi_new_1_secret" {
		t.Errorf("charge %q, client secret %q, want the new charge in both", f.db.payment.GatewayChargeID, res.ClientSecret)
	}
	if len(f.gw.amounts) != 1 || f.gw.amounts[0] != 1500 {
		t.Errorf("charged %v, want [1500]", f.gw.amounts)
	}
	// ต้องเป็นชื่อ gateway ที่ใช้จริง ไม่ใช่ค่าตายตัว ไม่งั้นดูจาก DB ไม่ออกว่าเงินผ่าน Stripe หรือของจำลอง
	if f.db.payment.Gateway != "FAKE" {
		t.Errorf("payment gateway %q, want FAKE", f.db.payment.Gateway)
	}
}

func TestPay_GatewayDown_MarksFailedAndCanRetry(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusConfirmed, "")
	f.gw.chargeErr = errors.New("stripe: 503")
	if _, err := f.pay(); err == nil {
		t.Fatal("ProcessPayment returned nil, want an error")
	}
	f.want(domain.OrderStatusConfirmed, domain.PaymentStatusFailed)

	f.gw.chargeErr = nil
	if _, err := f.pay(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending, "ORDER_AWAITING_PAYMENT")
}

// ─── มีคนเปลี่ยน order ระหว่างรอ gateway ───────────────────────────────────────

// ลูกค้ากดยกเลิกในอีกแท็บระหว่างรอ QR → ไม่คืน QR ให้ และปิด charge ที่เพิ่งออก
func TestPay_OrderCancelledWhileCreatingQR_ClosesTheNewCharge(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusConfirmed, "")
	f.gw.onCharge = func() { f.db.order.Status = domain.OrderStatusCancelled }

	if res, err := f.pay(); err == nil || res != nil {
		t.Fatalf("ProcessPayment = (%v, %v), want (nil, conflict)", res, err)
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusFailed)
	f.wantCancelledCharges("pi_new_1")
	if f.db.payment.GatewayChargeID != "pi_new_1" {
		t.Errorf("charge ID %q, want pi_new_1 so a late webhook can still find it", f.db.payment.GatewayChargeID)
	}
}

// gateway ที่ตัดเงินทันที: order ถูกยกเลิกระหว่างรอ → ห้ามเป็น PAID ต้องจดคืนเงิน
func TestPay_OrderCancelledWhileCharging_RequestsRefund(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusConfirmed, "")
	f.gw.chargeResult = "SUCCESS"
	f.gw.onCharge = func() { f.db.order.Status = domain.OrderStatusCancelled }

	if _, err := f.pay(); err == nil {
		t.Fatal("ProcessPayment returned nil, want a conflict telling the customer the order is gone")
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusRefundPending)
	if f.db.payment.GatewayChargeID != "pi_new_1" {
		t.Errorf("charge ID %q, want pi_new_1 for the refund worker", f.db.payment.GatewayChargeID)
	}
}

// กดจ่ายสองครั้งพร้อมกัน: อีก request บันทึก QR ของมันไปก่อน → ห้ามเขียนทับ ปิดตัวของเราแทน
// ถ้าเขียนทับ ลูกค้าที่สแกน QR แรกจะจ่ายเงินที่ไม่มี payment ไหนรู้จัก
func TestPay_AnotherRequestSavedItsChargeFirst_KeepsTheirs(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusConfirmed, "")
	f.gw.onCharge = func() {
		f.db.order.Status = domain.OrderStatusAwaitingPayment
		f.db.payment.GatewayChargeID = "pi_other_tab"
	}
	if _, err := f.pay(); err == nil {
		t.Fatal("ProcessPayment returned nil, want a conflict")
	}
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	f.wantCancelledCharges("pi_new_1")
	if f.db.payment.GatewayChargeID != "pi_other_tab" {
		t.Errorf("charge ID %q, want pi_other_tab kept", f.db.payment.GatewayChargeID)
	}
}

// gateway ล้มระหว่างที่อีก request ทำสำเร็จไปแล้ว → ห้าม mark FAILED ทับของเขา
func TestPay_GatewayFailsAfterAnotherRequestSucceeded_KeepsTheirs(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusConfirmed, "")
	f.gw.chargeErr = errors.New("stripe: 503")
	f.gw.onCharge = func() {
		f.db.order.Status = domain.OrderStatusPaid
		f.db.payment.Status = domain.PaymentStatusSuccess
		f.db.payment.GatewayChargeID = "pi_other_tab"
	}
	if _, err := f.pay(); err == nil {
		t.Fatal("ProcessPayment returned nil, want an error")
	}
	f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess)
}

// ─── ขอ QR ใหม่ ────────────────────────────────────────────────────────────────

func TestRepay_OpenPreviousCharge_CancelsItBeforeIssuingNew(t *testing.T) {
	f := newRepayFixture(t, gateway.ChargeStatusOpen)
	f.gw.onCharge = func() { f.wantCancelledCharges(testChargeID) } // ตัวเก่าต้องปิดก่อนออกตัวใหม่
	res, err := f.pay()
	if err != nil {
		t.Fatalf("ProcessPayment: %v", err)
	}
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	if f.db.payment.GatewayChargeID != "pi_new_1" || res.ClientSecret != "pi_new_1_secret" {
		t.Errorf("charge %q, client secret %q, want the new charge in both", f.db.payment.GatewayChargeID, res.ClientSecret)
	}
}

func TestRepay_PreviousAlreadyCanceled_IssuesNewWithoutCancel(t *testing.T) {
	f := newRepayFixture(t, gateway.ChargeStatusCanceled)
	if _, err := f.pay(); err != nil {
		t.Fatalf("ProcessPayment: %v", err)
	}
	f.wantCancelledCharges()
	if len(f.gw.charges) != 1 {
		t.Errorf("charges %v, want one new charge", f.gw.charges)
	}
}

// ออก QR ใหม่ไม่ได้ถ้ายังไม่แน่ใจว่าตัวเก่าปิดแล้ว ไม่งั้นลูกค้าอาจจ่ายสองรอบ
func TestRepay_PreviousChargeNotClosed_RefusesNewCharge(t *testing.T) {
	cases := map[string]func(*fakeGateway){
		"already paid, webhook late": func(g *fakeGateway) { g.chargeStatus[testChargeID] = gateway.ChargeStatusSucceeded },
		"still processing":           func(g *fakeGateway) { g.chargeStatus[testChargeID] = gateway.ChargeStatusProcessing },
		"paid just before cancel":    func(g *fakeGateway) { g.cancelErr = errors.New("payment_intent_unexpected_state") },
		"gateway unreachable":        func(g *fakeGateway) { g.statusErr = errors.New("stripe: 503") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRepayFixture(t, gateway.ChargeStatusOpen)
			setup(f.gw)
			if _, err := f.pay(); err == nil {
				t.Fatal("ProcessPayment returned nil, want it refused")
			}
			if len(f.gw.charges) != 0 {
				t.Errorf("charges %v, want none", f.gw.charges)
			}
			f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)

			// เงินของ QR เก่าเข้ามาทีหลัง → webhook ต้องยังหา payment เจอและปิดเป็น PAID
			if err := f.webhook("SUCCESS"); err != nil {
				t.Fatalf("webhook for the old charge: %v", err)
			}
			f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess, "ORDER_PAID")
		})
	}
}

// payment ที่เงินเข้าแล้ว / รอคืน / คืนแล้ว ห้ามเอา record มาใช้ซ้ำ
func TestPay_SettledPayment_Refused(t *testing.T) {
	for _, settled := range []domain.PaymentStatus{domain.PaymentStatusSuccess, domain.PaymentStatusRefundPending, domain.PaymentStatusRefunded} {
		t.Run(string(settled), func(t *testing.T) {
			f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, settled)
			if _, err := f.pay(); err == nil {
				t.Fatal("ProcessPayment returned nil, want a conflict")
			}
			if len(f.gw.charges) != 0 {
				t.Errorf("charges %v, want none", f.gw.charges)
			}
		})
	}
}
