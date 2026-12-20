package command

import (
	"context"
	"errors"
	"order_service/internal/core/domain"
	"testing"
)

func (f *paymentFixture) cancel() error {
	return f.svc.CancelOrder(context.Background(), testOrderID, testCustomer, "changed my mind")
}

// ยกเลิก order ที่จ่ายแล้ว: จดคืนเงินพร้อมกับยกเลิก ไม่เรียก gateway เลย (Stripe ล่มก็ยกเลิกได้)
func TestCancel_PaidOrder_RequestsRefundWithoutCallingGateway(t *testing.T) {
	cancels := map[string]func(*paymentFixture) error{
		"customer": (*paymentFixture).cancel,
		"admin": func(f *paymentFixture) error {
			return f.svc.AdminCancelOrder(context.Background(), testOrderID, "out of stock")
		},
	}
	for who, cancel := range cancels {
		t.Run(who, func(t *testing.T) {
			f := newPaymentFixture(t, domain.OrderStatusPaid, domain.PaymentStatusSuccess)
			if err := cancel(f); err != nil {
				t.Fatalf("cancel: %v", err)
			}
			f.want(domain.OrderStatusCancelled, domain.PaymentStatusRefundPending, "ORDER_CANCELLED")
			if len(f.gw.refunds) != 0 {
				t.Errorf("refunds %v, want none here: the refund worker sends them", f.gw.refunds)
			}
		})
	}
}

// จดคืนเงินไม่ได้ → order ต้องยัง PAID ไม่มีสถานะ "ยกเลิกแล้วแต่ไม่มีใครรู้ว่าต้องคืนเงิน"
func TestCancel_RefundRequestNotSaved_KeepsOrderPaid(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusPaid, domain.PaymentStatusSuccess)
	f.payments.updateErr = errors.New("db down")
	if err := f.cancel(); err == nil {
		t.Fatal("CancelOrder returned nil, want an error")
	}
	f.want(domain.OrderStatusPaid, domain.PaymentStatusSuccess)
}

// webhook commit PAID ระหว่างที่การยกเลิกรอ lock → ต้องเห็น PAID แล้วจดคืนเงิน ไม่ใช่ยกเลิกเฉยๆ
func TestCancel_PaidWhileWaitingForLock_RequestsRefund(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	f.db.beforeLock = func() {
		f.db.order.Status = domain.OrderStatusPaid
		f.db.payment.Status = domain.PaymentStatusSuccess
	}
	if err := f.cancel(); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusRefundPending, "ORDER_CANCELLED")
}

// ยกเลิกก่อน แล้วเงินเพิ่งเข้า → จบที่จดคืนเงินเหมือนกัน ไม่ว่าใครมาก่อน
func TestCancel_ThenPaymentArrives_RequestsRefund(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusAwaitingPayment, domain.PaymentStatusPending)
	if err := f.cancel(); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}
	if err := f.webhook("SUCCESS"); err != nil {
		t.Fatalf("HandlePaymentWebhook: %v", err)
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusRefundPending, "ORDER_CANCELLED")
}

func TestCancel_Twice_SecondIsRefusedAndRefundStaysRequested(t *testing.T) {
	f := newPaymentFixture(t, domain.OrderStatusPaid, domain.PaymentStatusSuccess)
	if err := f.cancel(); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}
	if err := f.cancel(); err == nil {
		t.Error("second CancelOrder returned nil, want a conflict")
	}
	f.want(domain.OrderStatusCancelled, domain.PaymentStatusRefundPending, "ORDER_CANCELLED")
}
