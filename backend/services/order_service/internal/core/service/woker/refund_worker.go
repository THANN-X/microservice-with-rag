// WHAT: RefundWorker — background worker ที่สั่งคืนเงินทุก payment ที่อยู่ใน REFUND_PENDING
//
// ใครเป็นคนจด REFUND_PENDING?
//   - ยกเลิก order ที่ PAID แล้ว (CancelOrder / AdminCancelOrder)
//   - เงินเข้ามาหลัง order ถูกยกเลิกไปแล้ว (webhook / ProcessPayment / PaymentTimeoutChecker)
//
// WHY แยกเป็น worker แทนที่จะสั่งคืนเงินตอนยกเลิกเลย?
//   - คืนเงินที่ gateway กับ commit ใน DB ทำพร้อมกันไม่ได้ ดับตรงกลางแล้วสองฝั่งไม่ตรงกัน
//   - จดลง DB ก่อน แล้ว worker ทำซ้ำได้จนสำเร็จ:
//     gateway ล่ม                       → ยัง REFUND_PENDING → รอบหน้าลองใหม่
//     ดับหลังคืนเงินแต่ก่อนจด REFUNDED  → รอบหน้าสั่งซ้ำ gateway ตอบว่าคืนไปแล้ว → จด REFUNDED
package worker

import (
	"context"
	"fmt"
	"logs"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	repo "order_service/internal/core/port/repo"
	"time"
)

// refundOverdueAfter: ค้างนานกว่านี้ = ไม่ใช่แค่ gateway สะดุด ต้องให้คนไปดู (เช่น ยอดเงินใน Stripe ไม่พอคืน)
const refundOverdueAfter = 1 * time.Hour

type RefundWorker struct {
	paymentRepo repo.PaymentRepository
	gateway     gateway.PaymentGateway
	interval    time.Duration
}

func NewRefundWorker(paymentRepo repo.PaymentRepository, paymentGateway gateway.PaymentGateway, interval time.Duration) *RefundWorker {
	return &RefundWorker{paymentRepo: paymentRepo, gateway: paymentGateway, interval: interval}
}

func (w *RefundWorker) Start(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	logs.Info("Refund Worker started...")

	for {
		select {
		case <-ctx.Done():
			logs.Info("Refund Worker stopping...")
			return
		case <-ticker.C:
			w.refundPending(ctx)
		}
	}
}

func (w *RefundWorker) refundPending(ctx context.Context) {
	defer logs.Recover("refund worker") // พังรอบนี้ → รอบหน้ายังทำต่อ

	payments, err := w.paymentRepo.FindRefundPending(ctx)
	if err != nil {
		logs.Error("Failed to fetch payments waiting for a refund: " + err.Error())
		return
	}

	for _, p := range payments {
		if ctx.Err() != nil {
			return
		}
		// WHY ไม่หยุดเมื่อพังตัวเดียว? — แต่ละก้อนไม่เกี่ยวกัน ตัวที่คืนไม่ได้ต้องไม่ขวางตัวอื่น
		// ดัก panic ทีละรายการ → ตัวที่พังไม่ทำให้ service ดับ และไม่บังตัวที่ต่อคิวอยู่
		if err := logs.Protect("refund worker", func() error { return w.refund(ctx, p) }); err != nil {
			// UpdatedAt = เวลาที่จดว่าต้องคืนเงิน (ล้มแล้วเราไม่แตะ row นี้ อายุจึงนับถูก)
			age := time.Since(p.UpdatedAt).Round(time.Second)
			msg := fmt.Sprintf("Refund for order %s (charge %s) still pending after %s, will retry: %v", p.OrderID, p.GatewayChargeID, age, err)
			if age > refundOverdueAfter {
				logs.Error(msg + " — needs manual attention")
			} else {
				logs.Warn(msg)
			}
		}
	}
}

func (w *RefundWorker) refund(ctx context.Context, p *domain.Payment) error {
	if p.GatewayChargeID == "" {
		return fmt.Errorf("payment %s has no gateway charge ID", p.ID)
	}

	// amount 0 = คืนเต็มจำนวนที่ gateway ตัดจริง (ไม่พึ่ง payment.Amount ใน DB)
	// เรียกนอก TX: ไม่ถือ lock ระหว่างรอ gateway และสั่งซ้ำได้โดยเงินไม่ออกสองรอบ
	if err := w.gateway.Refund(ctx, p.GatewayChargeID, 0); err != nil {
		return err
	}

	updated, err := w.paymentRepo.MarkRefundedIfPending(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("refunded at gateway but could not save it: %w", err)
	}
	if updated {
		logs.Info(fmt.Sprintf("Refunded charge %s for order %s", p.GatewayChargeID, p.OrderID))
	}
	return nil
}
