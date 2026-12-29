// WHAT: PaymentTimeoutChecker — background worker ที่จัดการ order ที่รอชำระนานเกินกำหนด
//
// WHY ต้องมี timeout checker?
//   - ลูกค้า generate QR Code PromptPay แต่ไม่จ่าย → order ค้างใน AWAITING_PAYMENT ตลอดไป
//   - Stock ถูก reserve อยู่ → สินค้าหมดหน้าร้านโดยไม่จำเป็น
//   - Timeout checker จะ cancel order → trigger OrderCancelledEvent → product_service release stock
//
// ดูแล 2 สถานะ (ทั้งคู่จอง stock ไว้แล้ว):
//   - AWAITING_PAYMENT : ออก QR / client_secret ให้แล้วแต่เงินยังไม่เข้า
//   - CONFIRMED        : ลูกค้าไม่เคยกดจ่าย หรือกดแล้วแต่ออก charge ไม่สำเร็จ
//     ReservationTimeoutChecker ดูแค่ PENDING → ถ้าไม่ดูตรงนี้ stock จะถูกจองค้างตลอดไป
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

// unpaidConfirmedBatch จำนวน order CONFIRMED สูงสุดที่เก็บต่อรอบ ที่เหลือรอรอบถัดไป
const unpaidConfirmedBatch = 100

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
	defer logs.Recover("payment timeout checker") // พังรอบนี้ → รอบหน้ายังทำต่อ

	// WHY ไม่ return เมื่อ query แรกพัง? — สอง query ไม่เกี่ยวกัน พังตัวเดียวไม่ควรทำให้อีกกลุ่มค้างไปด้วย
	awaiting, err := c.cmdRepo.FindExpiredPaymentOrders(ctx, c.timeout)
	if err != nil {
		logs.Error("Failed to fetch expired payment orders: " + err.Error())
	}
	unpaid, err := c.cmdRepo.FindUnpaidConfirmedOrders(ctx, c.timeout, unpaidConfirmedBatch)
	if err != nil {
		logs.Error("Failed to fetch unpaid confirmed orders: " + err.Error())
	}

	for _, order := range append(awaiting, unpaid...) {
		// ดัก panic ทีละใบ → ใบที่พังไม่ทำให้ service ดับ และไม่บังใบที่ต่อคิวอยู่
		if err := logs.Protect("payment timeout checker", func() error { return c.resolveExpiredOrder(ctx, order.ID, order.Status) }); err != nil {
			// order ยังอยู่สถานะเดิม → query ข้างบนจะหยิบมาอีกในรอบหน้า
			logs.Error(fmt.Sprintf("Expired order %s left as is, will retry next tick: %v", order.ID, err))
		}
	}
}

// resolveExpiredOrder ถาม gateway ก่อนว่าเงินเข้าแล้วหรือยัง แล้วค่อยเลือกว่าจะ reconcile หรือ cancel
//
// WHY เรียก gateway นอก TX?
//   - Stripe HTTP call ใช้เวลาหลักวินาที ถ้าอยู่ใน TX จะถือ connection/lock ไว้ตลอด
//   - ใน TX เราโหลด order ใหม่พร้อม lock อยู่แล้ว จึงไม่พลาดถ้า webhook มาแทรก
//
// found คือสถานะตอนที่ query เจอ (AWAITING_PAYMENT หรือ CONFIRMED)
func (c *PaymentTimeoutChecker) resolveExpiredOrder(ctx context.Context, orderID string, found domain.OrderStatus) error {
	payment, err := c.paymentRepo.FindByOrderID(ctx, orderID)
	if err != nil && !errors.Is(err, domain.ErrPaymentNotFound) {
		return fmt.Errorf("load payment: %w", err)
	}
	// ไม่มี charge ที่ gateway (Charge() ล้มก่อนได้ ID) → ไม่มีเงินให้เช็ค cancel ได้เลย
	if payment == nil || payment.GatewayChargeID == "" {
		return c.cancelExpiredOrder(ctx, orderID, "", found)
	}
	chargeID := payment.GatewayChargeID

	// WHY order ที่เจอตอน CONFIRMED ต้องเช็คสถานะซ้ำก่อนแตะ charge?
	//   - charge ID กับ AWAITING_PAYMENT ถูกเขียนใน TX เดียวกัน → CONFIRMED ปกติไม่มี charge
	//     ถ้ามี = ลูกค้าเพิ่งกดจ่ายหลัง query ของเรา → QR ที่เพิ่งได้ไปจะถูกปิดทิ้งทั้งที่ยังไม่หมดเวลา
	//   - อ่าน payment ก่อน order เสมอ: ถ้าเห็น charge ใหม่แล้ว อ่าน order ทีหลังต้องเห็น AWAITING_PAYMENT ด้วย
	//   - ถ้ายังเป็น CONFIRMED อยู่จริง (ข้อมูลเก่า/แก้ DB ด้วยมือ) → ถาม gateway ต่อเหมือน AWAITING_PAYMENT
	if found == domain.OrderStatusConfirmed {
		order, err := c.cmdRepo.GetOrderByID(ctx, orderID)
		if err != nil {
			return fmt.Errorf("reload order: %w", err)
		}
		if order.Status != found {
			return nil
		}
	}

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
		return c.cancelExpiredOrder(ctx, orderID, chargeID, found)

	case gateway.ChargeStatusCanceled:
		return c.cancelExpiredOrder(ctx, orderID, chargeID, found)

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
		case domain.OrderStatusAwaitingPayment, domain.OrderStatusConfirmed:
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
//
// WHY ยกเลิกเฉพาะเมื่อสถานะยังเป็น found?
//   - เจอตอน CONFIRMED แล้วกลายเป็น AWAITING_PAYMENT = ลูกค้าเพิ่งเริ่มจ่าย → ได้เวลารอจ่ายเต็มรอบใหม่
//   - ถ้าเรายกเลิกก่อน ลูกค้าที่กำลังรอ gateway จะกลับมาเจอ CANCELLED (ProcessPayment ข้อ 4)
//     → ไม่ได้ QR และ charge ที่เพิ่งออกถูกปิด หรือถูกจดคืนเงินถ้าตัดไปแล้ว
func (c *PaymentTimeoutChecker) cancelExpiredOrder(ctx context.Context, orderID, chargeID string, found domain.OrderStatus) error {
	return c.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// โหลดใหม่ใน TX + lock แถว — ระหว่างที่คุยกับ gateway order อาจถูกจ่ายหรือยกเลิกไปแล้ว
		order, err := c.cmdRepo.GetOrderByIDForUpdate(txCtx, orderID)
		if err != nil {
			return err
		}
		if order.Status != found {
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

		if found == domain.OrderStatusConfirmed {
			err = order.ExpireUnpaid()
			if payment != nil && chargeID == "" && payment.Status == domain.PaymentStatusPending {
				// PENDING ที่ไม่มี charge ID = เริ่มจ่ายแล้วแต่ไม่เคยได้จดผล (service ดับระหว่างรอ gateway)
				// WHY ยกเลิกได้? — Stripe: QR/client_secret ส่งให้ลูกค้าหลังจด charge ID เท่านั้น
				//   → PaymentIntent ที่ตกค้างไม่มีใครมีทางจ่ายได้
				// WHY ยัง log? — gateway ที่ตัดเงินทันทีไม่มีหลักประกันนี้ และ DB ไม่มี charge ID ให้ถามกลับ
				logs.Warn(fmt.Sprintf("Order %s expired with a payment attempt that never recorded its charge (payment %s, gateway %s); look for this order ID at the gateway if the customer reports a charge", orderID, payment.ID, payment.Gateway))
			}
		} else {
			err = order.MarkPaymentFailed("payment timeout")
		}
		if err != nil {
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

		logs.Info(fmt.Sprintf("Cancelled expired order %s (was %s) due to payment timeout", orderID, found))
		return nil
	})
}
