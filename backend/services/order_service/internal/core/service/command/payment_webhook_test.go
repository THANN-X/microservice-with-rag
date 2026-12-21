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
	return f.webhookFor(testChargeID, status)
}

func (f *paymentFixture) webhookFor(chargeID, status string) error {
	f.gw.event = &gateway.WebhookEvent{ChargeID: chargeID, OrderID: testOrderID, Status: status}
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

// บัตรถูกปฏิเสธ = จ่ายครั้งนี้ไม่ผ่าน ไม่ใช่ลูกค้าเลิกซื้อ → order ต้องรอจ่ายต่อ และห้ามคืน stock
func TestWebhook_FailedForAwaitingOrder_KeepsOrderOpen(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	if err := f.webhook("FAILED"); err != nil {
		t.Fatalf("HandlePaymentWebhook: %v", err)
	}
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusFailed)
}

// บัตรใบแรกไม่ผ่าน → จ่าย order เดิมด้วยใบใหม่ → PAID
func TestWebhook_DeclinedThenPaidWithAnotherCard_MarksPaid(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusConfirmed, "")
	if _, err := f.pay(); err != nil {
		t.Fatalf("first attempt: %v", err)
	}
	if err := f.webhookFor("pi_new_1", "FAILED"); err != nil {
		t.Fatalf("webhook for the declined card: %v", err)
	}
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusFailed, "ORDER_AWAITING_PAYMENT")

	// PaymentIntent ที่บัตรไม่ผ่านยังเปิดอยู่ที่ Stripe → ต้องปิดก่อนออกตัวใหม่
	f.gw.chargeStatus = map[string]gateway.ChargeStatus{"pi_new_1": gateway.ChargeStatusOpen}
	if _, err := f.pay(); err != nil {
		t.Fatalf("second attempt: %v", err)
	}
	f.wantCancelledCharges("pi_new_1")
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending, "ORDER_AWAITING_PAYMENT")
	if got := f.db.payment.FailedReason; got != "" {
		t.Errorf("failed reason %q on the new attempt, want it cleared", got)
	}

	// payment_failed ของใบแรกถูกส่งซ้ำมาช้า → ต้องไม่ทำให้รอบใหม่กลายเป็น FAILED
	if err := f.webhookFor("pi_new_1", "FAILED"); err != nil {
		t.Fatalf("late webhook for the declined card: %v", err)
	}
	f.want(domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending, "ORDER_AWAITING_PAYMENT")

	if err := f.webhookFor("pi_new_2", "SUCCESS"); err != nil {
		t.Fatalf("webhook for the second card: %v", err)
	}
	f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess, "ORDER_AWAITING_PAYMENT", "ORDER_PAID")
}

// บัตรไม่ผ่านแล้วจ่าย PaymentIntent เดิมสำเร็จ → payment ที่ SUCCESS ต้องไม่มีเหตุผลที่ล้มเหลวค้างอยู่
func TestWebhook_SameChargeSucceedsAfterDecline_ClearsFailedReason(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	for _, status := range []string{"FAILED", "SUCCESS"} {
		if err := f.webhook(status); err != nil {
			t.Fatalf("webhook %s: %v", status, err)
		}
	}
	f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess, "ORDER_PAID")
	if got := f.db.payment.FailedReason; got != "" {
		t.Errorf("failed reason %q on a successful payment, want it cleared", got)
	}
}

// webhook มาสลับลำดับ: PaymentIntent เดียวกันจ่ายสำเร็จแล้ว แต่ payment_failed ของรอบก่อนเพิ่งมาถึง
func TestWebhook_FailedArrivesAfterSuccess_StaysPaid(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	for _, status := range []string{"SUCCESS", "FAILED"} {
		if err := f.webhook(status); err != nil {
			t.Fatalf("webhook %s: %v", status, err)
		}
	}
	f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess, "ORDER_PAID")
}

// payment_failed มาหลัง order ถูกยกเลิกไปแล้ว → ตอบ 200 ไม่ใช่ 500 วนไม่จบ
func TestWebhook_FailedForCancelledOrder_NoError(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusCancelled, domain.PaymentStatusPending)
	if err := f.webhook("FAILED"); err != nil {
		t.Fatalf("HandlePaymentWebhook: %v", err)
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusFailed)
}
