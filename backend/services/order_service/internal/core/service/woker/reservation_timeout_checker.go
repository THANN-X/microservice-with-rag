// WHAT: ReservationTimeoutChecker — background worker ที่ยกเลิก order ที่ค้าง PENDING นานเกินกำหนด
//
// WHY ต้องมี?
//   - order ออกจาก PENDING ได้ทางเดียว: product_service จองสต็อกแล้วตอบผลกลับมา (HandleStockResult)
//   - ถ้า ORDER_CREATED ไปจบที่ order.events.dlq (เช่น DB ฝั่ง product ล่มนานเกิน retry)
//     จะไม่มีคำตอบกลับมาเลย → order ค้าง "รอดำเนินการ" ถาวร ลูกค้ากดลองใหม่กี่รอบก็ไม่ผ่าน
//   - PaymentTimeoutChecker ดูแลแค่ CONFIRMED กับ AWAITING_PAYMENT ไม่ครอบคลุมเคสนี้
//
// WHY ยกเลิกได้โดยไม่ต้องคืน stock?
//   - ณ เวลานั้น order service ไม่เคยได้ยินว่าจองสำเร็จ → ใช้ ExpireReservation (ไม่ raise OrderCancelledEvent)
//   - ถ้าภายหลังมีคน replay ORDER_CREATED แล้วจองสำเร็จ → HandleStockResult เจอ "SUCCESS + CANCELLED"
//     → RequestStockRelease() คืน stock ให้เองอยู่แล้ว
package worker

import (
	"context"
	"fmt"
	"logs"
	"order_service/internal/core/domain"
	repo "order_service/internal/core/port/repo"
	"time"
)

// reservationTimeoutBatch จำนวน order สูงสุดที่เก็บต่อรอบ ที่เหลือรอรอบถัดไป
const reservationTimeoutBatch = 100

type ReservationTimeoutChecker struct {
	cmdRepo repo.OrderCommandRepository
	timeout time.Duration // order ที่ PENDING นานกว่านี้ถือว่าค้าง
}

func NewReservationTimeoutChecker(cmdRepo repo.OrderCommandRepository, timeout time.Duration) *ReservationTimeoutChecker {
	return &ReservationTimeoutChecker{
		cmdRepo: cmdRepo,
		timeout: timeout,
	}
}

func (c *ReservationTimeoutChecker) Start(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	logs.Info("Reservation Timeout Checker started...")

	for {
		select {
		case <-ctx.Done():
			logs.Info("Reservation Timeout Checker stopping...")
			return
		case <-ticker.C:
			c.checkStale(ctx)
		}
	}
}

func (c *ReservationTimeoutChecker) checkStale(ctx context.Context) {
	defer logs.Recover("reservation timeout checker") // พังรอบนี้ → รอบหน้ายังทำต่อ

	orders, err := c.cmdRepo.FindStalePendingOrders(ctx, c.timeout, reservationTimeoutBatch)
	if err != nil {
		logs.Error("Failed to fetch stale pending orders: " + err.Error())
		return
	}

	for _, order := range orders {
		// WHY ไม่หยุดเมื่อพังตัวเดียว? — order แต่ละตัวอยู่คนละ TX ไม่เกี่ยวกัน รอบหน้าจะลองตัวที่พังใหม่เอง
		// ดัก panic ทีละใบ → ใบที่พังไม่ทำให้ service ดับ และไม่บังใบที่ต่อคิวอยู่
		if err := logs.Protect("reservation timeout checker", func() error { return c.expireOrder(ctx, order.ID) }); err != nil {
			logs.Error(fmt.Sprintf("Failed to expire pending order %s: %v", order.ID, err))
		}
	}
}

func (c *ReservationTimeoutChecker) expireOrder(ctx context.Context, orderID string) error {
	return c.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// โหลดใหม่ใน TX + lock แถว — ระหว่าง query ข้างนอกกับตอนนี้ order อาจถูก confirm หรือลูกค้ายกเลิกไปแล้ว
		// และระหว่างที่เราถือ lock, HandleStockResult ที่จะ confirm order นี้ต้องรอจนเรา commit
		order, err := c.cmdRepo.GetOrderByIDForUpdate(txCtx, orderID)
		if err != nil {
			return err
		}
		if order.Status != domain.OrderStatusPending {
			return nil
		}

		if err := order.ExpireReservation(); err != nil {
			return err
		}

		// compare-and-set: เขียนเฉพาะถ้ายังเป็น PENDING (เขียนทับ CONFIRMED = stock ที่จองไว้จริงค้าง ไม่มีใครคืน)
		// NOTE: มี lock แล้วจึงไม่ควรแพ้ แต่เก็บไว้เป็นชั้นกันที่สอง เผื่อมี path ใหม่เขียน status โดยไม่ lock
		updated, err := c.cmdRepo.UpdateOrderStatusIf(txCtx, order.ID, domain.OrderStatusPending, order.Status)
		if err != nil {
			return err
		}
		if !updated {
			logs.Info(fmt.Sprintf("Pending order %s changed status before it could expire, skipping", order.ID))
			return nil
		}

		// SaveDomainEvents: OrderReservationFailedEvent → order_history ปิด order ให้ลูกค้าเห็นว่ายกเลิกแล้ว
		if err := c.cmdRepo.SaveDomainEvents(txCtx, order); err != nil {
			return err
		}

		logs.Warn(fmt.Sprintf("Cancelled order %s: no stock reservation result after %s", order.ID, c.timeout))
		return nil
	})
}
