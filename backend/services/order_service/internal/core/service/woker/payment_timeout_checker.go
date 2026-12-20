// WHAT: PaymentTimeoutChecker — background worker ที่จัดการ order ที่รอชำระนานเกินกำหนด
//
// WHY ต้องมี timeout checker?
//   - ลูกค้า generate QR Code PromptPay แต่ไม่จ่าย → order ค้างใน AWAITING_PAYMENT ตลอดไป
//   - Stock ถูก reserve อยู่ → สินค้าหมดหน้าร้านโดยไม่จำเป็น
//   - Timeout checker จะ cancel order → trigger OrderCancelledEvent → product_service release stock
//
// WHY ต้องถาม gateway ก่อน cancel?
//   - DB บอกแค่ว่า "ยังไม่ได้รับ webhook" ไม่ได้บอกว่า "ลูกค้ายังไม่จ่าย"
//   - webhook อาจมาช้า/หาย/ถูก reject (STRIPE_WEBHOOK_SECRET ผิด, endpoint ล่ม)
//     ถ้า cancel ตาม DB อย่างเดียว → ลูกค้าโดนตัดเงินแต่ order ถูกยกเลิก
//   - ถ้ายังไม่จ่ายจริง ต้อง cancel PaymentIntent ที่ Stripe ด้วย ไม่งั้นลูกค้ายังใช้
//     client_secret เดิมจ่ายได้หลัง order ถูกยกเลิกไปแล้ว
//
// การตัดสินใจต่อ 1 order (ทำทีละ order, order ไหนล้มไม่กระทบ order อื่น):
//
//	ไม่มี payment / ไม่มี charge ID  → cancel order (ไม่มีอะไรค้างที่ gateway)
//	gateway error                    → ไม่แตะ order, รอบหน้าลองใหม่
//	SUCCEEDED                        → reconcile เป็น PAID (ไม่ cancel)
//	PROCESSING                       → ไม่แตะ order, รอบหน้าลองใหม่
//	OPEN                             → cancel PaymentIntent ที่ gateway ก่อน แล้วค่อย cancel order
//	CANCELED                         → cancel order
//
// WHY ใช้ goroutine แทน cron job?
//   - Simple: ไม่ต้องการ external scheduler (cron) หรือ library
//   - Self-contained: lifecycle ผูกกับ application (ปิด app → worker หยุด ผ่าน ctx.Done())
package worker

import (
	"context"
	"errors"
	"fmt"
	"logs"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	repo "order_service/internal/core/port/repo"
	"time"
)

type PaymentTimeoutChecker struct {
	cmdRepo     repo.OrderCommandRepository
	paymentRepo repo.PaymentRepository
	gateway     gateway.PaymentGateway
	timeout     time.Duration // เวลาที่รอก่อน cancel (เช่น 30 นาที)
}

func NewPaymentTimeoutChecker(cmdRepo repo.OrderCommandRepository, paymentRepo repo.PaymentRepository, paymentGateway gateway.PaymentGateway, timeout time.Duration) *PaymentTimeoutChecker {
	return &PaymentTimeoutChecker{
		cmdRepo:     cmdRepo,
		paymentRepo: paymentRepo,
		gateway:     paymentGateway,
		timeout:     timeout,
	}
}

func (c *PaymentTimeoutChecker) Start(ctx context.Context) {
	// WHY ใช้ ticker แทน time.Sleep()?
	//   - ticker ทำงานตรงเวลา (ทุก 1 นาที) ไม่ว่า checkExpired จะใช้เวลานานแค่ไหน
	//   - sleep ทำให้ tick ช้าสะสม (drift) เช่น ถ้า checkExpired ใช้ 10 วินาที → loop ทำงานทุก 70 วิ
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	logs.Info("Payment Timeout Checker started...")

	for {
		select {
		case <-ctx.Done():
			// WHY รอ ctx.Done()?
			//   - เมื่อ main process shutdown (SIGTERM) → ctx ถูก cancel → worker หยุด gracefully
			logs.Info("Payment Timeout Checker stopping...")
			return
		case <-ticker.C:
			c.checkExpired(ctx)
		}
	}
}

func (c *PaymentTimeoutChecker) checkExpired(ctx context.Context) {
	orders, err := c.cmdRepo.FindExpiredPaymentOrders(ctx, c.timeout)
	if err != nil {
		logs.Error("Failed to fetch expired payment orders: " + err.Error())
		return
	}

	for _, order := range orders {
		if err := c.resolveExpiredOrder(ctx, order.ID); err != nil {
			// order ยังอยู่ AWAITING_PAYMENT → FindExpiredPaymentOrders จะหยิบมาอีกในรอบหน้า
			logs.Error(fmt.Sprintf("Expired order %s left as is, will retry next tick: %v", order.ID, err))
		}
	}
}

// resolveExpiredOrder ถาม gateway ก่อนว่าเงินเข้าแล้วหรือยัง แล้วค่อยเลือกว่าจะ reconcile หรือ cancel
//
// WHY เรียก gateway นอก TX?
//   - Stripe HTTP call ใช้เวลาหลักวินาที ถ้าอยู่ใน TX จะถือ connection/lock ไว้ตลอด
//   - ใน TX เราโหลด order ใหม่พร้อม lock อยู่แล้ว จึงไม่พลาดถ้า webhook มาแทรก
func (c *PaymentTimeoutChecker) resolveExpiredOrder(ctx context.Context, orderID string) error {
	payment, err := c.paymentRepo.FindByOrderID(ctx, orderID)
	if err != nil && !errors.Is(err, domain.ErrPaymentNotFound) {
		return fmt.Errorf("load payment: %w", err)
	}
	// ไม่มี charge ที่ gateway (Charge() ล้มก่อนได้ ID) → ไม่มีเงินให้เช็ค cancel ได้เลย
	if payment == nil || payment.GatewayChargeID == "" {
		return c.cancelExpiredOrder(ctx, orderID, "")
	}
	chargeID := payment.GatewayChargeID

	status, err := c.gateway.GetChargeStatus(ctx, chargeID)
	if err != nil {
		// WHY ไม่ cancel เมื่อถาม gateway ไม่ได้?
		//   - ไม่รู้ว่าเงินเข้าหรือยัง → cancel ไปอาจทำให้ลูกค้าเสียเงิน
		//   - order ค้างต่ออีก 1 นาทีเสียหายน้อยกว่ามาก รอบหน้าลองใหม่
		return fmt.Errorf("check charge %s at gateway: %w", chargeID, err)
	}

	switch status {
	case gateway.ChargeStatusSucceeded:
		return c.reconcilePaidOrder(ctx, orderID, chargeID)

	case gateway.ChargeStatusProcessing:
		logs.Info(fmt.Sprintf("Expired order %s: charge %s still processing at gateway, waiting", orderID, chargeID))
		return nil

	case gateway.ChargeStatusOpen:
		// WHY cancel ที่ gateway ก่อน cancel order?
		//   - ถ้า cancel order ก่อนแล้ว gateway ล้ม → order CANCELLED แต่ client_secret ยังจ่ายได้
		//   - ลำดับนี้ถ้า gateway ล้ม → order ยัง AWAITING_PAYMENT → รอบหน้าลองใหม่ทั้งชุด
		//   - ถ้าลูกค้าจ่ายสำเร็จพอดีก่อน cancel → Stripe ปฏิเสธ cancel → รอบหน้าเห็น SUCCEEDED → reconcile
		if err := c.gateway.CancelCharge(ctx, chargeID); err != nil {
			return fmt.Errorf("cancel charge %s at gateway: %w", chargeID, err)
		}
		return c.cancelExpiredOrder(ctx, orderID, chargeID)

	case gateway.ChargeStatusCanceled:
		return c.cancelExpiredOrder(ctx, orderID, chargeID)

	default:
		return fmt.Errorf("unknown charge status %q for charge %s", status, chargeID)
	}
}

// reconcilePaidOrder ปิด order เป็น PAID เมื่อ gateway ยืนยันว่าเงินเข้าแล้วแต่ webhook ไม่มาถึง
//
// WHY reconcile เป็น PAID แทนที่จะ refund?
//   - ลูกค้าตั้งใจซื้อและจ่ายเงินครบแล้ว ปัญหาอยู่ที่ webhook ของเราเอง ไม่ใช่ที่ลูกค้า
//   - order ยัง AWAITING_PAYMENT = stock ยังถูก reserve อยู่ (ยังไม่เคยส่ง OrderCancelledEvent)
//     → ส่งของได้ทันที ไม่ต้องจองใหม่ ไม่เสี่ยงของหมด
//   - refund แย่กว่าทุกด้าน: ลูกค้าไม่ได้ของ, เงินกลับบัตรใช้เวลาหลายวัน,
//     และ Stripe ไม่คืนค่าธรรมเนียมของ charge ที่ refund
//   - ใช้ state transition เดียวกับ HandlePaymentWebhook case SUCCESS
//     (payment.MarkSuccess + order.MarkPaid + OrderPaidEvent) → downstream เห็นเหมือนกันทุกประการ
func (c *PaymentTimeoutChecker) reconcilePaidOrder(ctx context.Context, orderID, chargeID string) error {
	return c.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		order, err := c.cmdRepo.GetOrderByIDForUpdate(txCtx, orderID)
		if err != nil {
			return err
		}
		payment, err := c.paymentRepo.FindByGatewayChargeID(txCtx, chargeID)
		if err != nil {
			return fmt.Errorf("load payment for charge %s: %w", chargeID, err)
		}
		if payment.Settled() {
			return nil // webhook มาถึงระหว่างที่เราถาม gateway → จัดการไปแล้ว
		}
		payment.MarkSuccess(chargeID)

		switch order.Status {
		case domain.OrderStatusAwaitingPayment:
			if err := order.MarkPaid(); err != nil {
				return err
			}
			if err := c.cmdRepo.UpdateOrderStatus(txCtx, orderID, order.Status); err != nil {
				return err
			}

		case domain.OrderStatusCancelled:
			// ลูกค้ายกเลิกระหว่างที่เราถาม gateway และเงินเข้าแล้ว
			// WHY ต้องจดที่นี่? — webhook ไม่มา และรอบหน้า checker ไม่หยิบ order ที่ CANCELLED แล้ว
			payment.MarkRefundPending()

		default:
			return fmt.Errorf("charge %s succeeded at gateway but order %s is %s; needs manual reconciliation", chargeID, orderID, order.Status)
		}

		if err := c.paymentRepo.UpdateStatus(txCtx, payment); err != nil {
			return err
		}
		if err := c.cmdRepo.SaveDomainEvents(txCtx, order); err != nil {
			return err
		}

		// WHY log เป็น Error ทั้งที่แก้ให้แล้ว?
		//   - แปลว่า webhook ไม่ทำงาน (secret ผิด / endpoint ล่ม) → order อื่นจะช้า 30 นาทีเหมือนกันหมด
		//   - ต้องให้คนเห็นใน log แล้วไปแก้ต้นเหตุ
		logs.Error(fmt.Sprintf("Order %s (%s) reconciled by timeout checker: charge %s succeeded at gateway but no webhook was processed. Check the webhook endpoint and STRIPE_WEBHOOK_SECRET.", orderID, order.Status, chargeID))
		return nil
	})
}

// cancelExpiredOrder ยกเลิก order และคืน stock — chargeID คือตัวที่ปิดที่ gateway ไปแล้ว ("" = ไม่เคยมี)
func (c *PaymentTimeoutChecker) cancelExpiredOrder(ctx context.Context, orderID, chargeID string) error {
	return c.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// โหลดใหม่ใน TX + lock แถว — ระหว่างที่คุยกับ gateway order อาจถูกจ่ายหรือยกเลิกไปแล้ว
		order, err := c.cmdRepo.GetOrderByIDForUpdate(txCtx, orderID)
		if err != nil {
			return err
		}
		if order.Status != domain.OrderStatusAwaitingPayment {
			return nil
		}

		payment, err := c.paymentRepo.FindByOrderID(txCtx, orderID)
		if err != nil && !errors.Is(err, domain.ErrPaymentNotFound) {
			return fmt.Errorf("load payment: %w", err)
		}
		// WHY ข้ามถ้า charge ID ไม่ตรง?
		//   - ลูกค้าเพิ่งกดขอ QR ใหม่ระหว่างที่เราปิดตัวเก่า → ตัวใหม่ยังเปิดอยู่ที่ gateway
		//     ยกเลิก order ตอนนี้ = ลูกค้าถือ QR ที่จ่ายได้ของ order ที่ตายแล้ว → รอบหน้าค่อยถามตัวใหม่
		if payment != nil && payment.GatewayChargeID != chargeID {
			logs.Info(fmt.Sprintf("Expired order %s got a new charge %s, checking it next tick", orderID, payment.GatewayChargeID))
			return nil
		}

		if err := order.MarkPaymentFailed("payment timeout"); err != nil {
			return err
		}
		if err := c.cmdRepo.UpdateOrderStatus(txCtx, orderID, order.Status); err != nil {
			return err
		}
		// payment record ต้องตรงกับ order ไม่งั้นรายงานจะเห็น payment ค้าง PENDING ของ order ที่ปิดไปแล้ว
		if payment != nil && payment.Status == domain.PaymentStatusPending {
			payment.MarkFailed("payment timeout")
			if err := c.paymentRepo.UpdateStatus(txCtx, payment); err != nil {
				return err
			}
		}

		// SaveDomainEvents: OrderCancelledEvent → product_service จะ release stock
		if err := c.cmdRepo.SaveDomainEvents(txCtx, order); err != nil {
			return err
		}

		logs.Info(fmt.Sprintf("Cancelled expired order %s due to payment timeout", orderID))
		return nil
	})
}
