package command

import (
	"context"
	"errors"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	dto "order_service/internal/core/port/service/dto"
	"testing"
)

func (f *paymentFixture) webhook(status string) error {
	f.gw.event = &gateway.WebhookEvent{ChargeID: testChargeID, OrderID: testOrderID, Status: status}
	return f.svc.HandlePaymentWebhook(context.Background(), &dto.PaymentWebhookReq{Signature: "t=1,v1=sig", Payload: []byte("{}")})
}

func TestWebhook_SucceededForAwaitingOrder_MarksPaid(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	if err := f.webhook("SUCCESS"); err != nil {
		t.Fatalf("HandlePaymentWebhook: %v", err)
	}
	f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess, "ORDER_PAID")
}

// เงินเข้ามาหลัง order ถูกยกเลิก (timeout / ลูกค้ากดยกเลิก) → จดว่าต้องคืน แล้วตอบ 200
// payment FAILED ต้องไม่ถูกมองว่า "จบแล้ว" ไม่งั้นลูกค้าเสียเงินเงียบๆ
func TestWebhook_SucceededForCancelledOrder_RequestsRefund(t *testing.T) {
	for _, before := range []domain.PaymentStatus{domain.PaymentStatusFailed, domain.PaymentStatusPending} {
		t.Run(string(before), func(t *testing.T) {
			f := newPaymentFixture(t, domain.OrderStatusCancelled, before)
			if err := f.webhook("SUCCESS"); err != nil {
				t.Fatalf("HandlePaymentWebhook: %v", err)
			}
			f.want(domain.OrderStatusCancelled, domain.PaymentStatusRefundPending)
			if f.db.payment.GatewayChargeID != testChargeID {
				t.Errorf("charge ID %q, want %s kept for the refund worker", f.db.payment.GatewayChargeID, testChargeID)
			}
		})
	}
}

// ลำดับที่เคยพัง: webhook มาตอน AWAITING_PAYMENT แต่ timeout checker commit CANCELLED + คืน stock ไปก่อนเราได้ lock
func TestWebhook_OrderCancelledWhileWaitingForLock_DoesNotOverwriteWithPaid(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	f.db.beforeLock = func() {
		f.db.order.Status = domain.OrderStatusCancelled
		f.db.payment.Status = domain.PaymentStatusFailed
	}
	if err := f.webhook("SUCCESS"); err != nil {
		t.Fatalf("HandlePaymentWebhook: %v", err)
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusRefundPending)
}

// webhook ซ้ำสองตัวพร้อมกัน: ตัวแรก commit ระหว่างที่ตัวที่สองรอ lock → ห้ามส่ง ORDER_PAID ซ้ำ
func TestWebhook_DuplicateProcessedWhileWaitingForLock_DoesNothing(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	f.db.beforeLock = func() {
		f.db.order.Status = domain.OrderStatusPaid
		f.db.payment.Status = domain.PaymentStatusSuccess
	}
	if err := f.webhook("SUCCESS"); err != nil {
		t.Fatalf("HandlePaymentWebhook: %v", err)
	}
	f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess)
}

// ส่งซ้ำหลังจดคืนเงิน / คืนเงินเสร็จแล้ว → ต้องไม่ถอยสถานะกลับไปคืนเงินอีกรอบ
func TestWebhook_RedeliveredAfterRefundRequested_DoesNothing(t *testing.T) {
	for _, settled := range []domain.PaymentStatus{domain.PaymentStatusRefundPending, domain.PaymentStatusRefunded} {
		for _, event := range []string{"SUCCESS", "FAILED"} {
			t.Run(string(settled)+"/"+event, func(t *testing.T) {
				f := newPaymentFixture(t, domain.OrderStatusCancelled, settled)
				if err := f.webhook(event); err != nil {
					t.Fatalf("HandlePaymentWebhook: %v", err)
				}
				f.want(domain.OrderStatusCancelled, settled)
			})
		}
	}
}

// จดไม่สำเร็จ → ต้องคืน error ให้ Stripe ส่งมาใหม่ และไม่มีอะไรเปลี่ยนค้างไว้ครึ่งทาง
func TestWebhook_SaveFails_RollsBackAndAsksForRedelivery(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	f.payments.updateErr = errors.New("db down")
	if err := f.webhook("SUCCESS"); err == nil {
		t.Fatal("HandlePaymentWebhook returned nil, want an error so Stripe redelivers")
	}
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)

	f.payments.updateErr = nil
	if err := f.webhook("SUCCESS"); err != nil {
		t.Fatalf("redelivery: %v", err)
	}
	f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess, "ORDER_PAID")
}

func TestWebhook_FailedForAwaitingOrder_CancelsOrder(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	if err := f.webhook("FAILED"); err != nil {
		t.Fatalf("HandlePaymentWebhook: %v", err)
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusFailed, "ORDER_CANCELLED")
}

// payment_failed มาหลัง order ถูกยกเลิกไปแล้ว → ตอบ 200 ไม่ใช่ 500 วนไม่จบ
func TestWebhook_FailedForCancelledOrder_NoError(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusCancelled, domain.PaymentStatusPending)
	if err := f.webhook("FAILED"); err != nil {
		t.Fatalf("HandlePaymentWebhook: %v", err)
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusFailed)
}
