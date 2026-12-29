// WHAT: OrderCommandService implementation — ประมวลผล write use cases ทั้งหมดสำหรับ Order
//
// WHY ต้องมี 3 repositories?
//   - cmdRepo    : เขียน/อ่าน Order aggregate (primary data store)
//   - outboxRepo : อ่าน outbox สำหรับ OutboxProcessor (ไม่ได้ใช้ใน command service โดยตรง)
//     แต่ SaveDomainEvents อยู่ใน cmdRepo → outboxRepo ส่งต่อให้ processor
//   - inboxRepo  : ตรวจสอบ/บันทึก processed message IDs (Inbox Pattern / Idempotency)
//
// Saga Flow ที่ service รองรับ:
//
//	PlaceOrder → [OrderCreatedEvent] → product_service reserves stock
//	HandleStockResult(SUCCESS) → ConfirmOrder → [OrderConfirmedEvent]
//	HandleStockResult(FAILED)  → MarkReservationFailed → CANCELLED (no event)
//	HandleStockResult(SUCCESS) + order CANCELLED → RequestStockRelease → [OrderCancelledEvent]
//	CancelOrder (CONFIRMED)    → Cancel → [OrderCancelledEvent] → product_service releases stock
package command

import (
	"context"
	"errors"
	"errs"
	"fmt"
	"logs"
	"order_service/internal/core/domain"
	gateway "order_service/internal/core/port/gateway"
	repo "order_service/internal/core/port/repo"
	service "order_service/internal/core/port/service"
	dto "order_service/internal/core/port/service/dto"
	"order_service/internal/core/port/service/mapper"
)

type orderCommandService struct {
	cmdRepo        repo.OrderCommandRepository
	inboxRepo      repo.InboxRepository
	paymentRepo    repo.PaymentRepository
	paymentGateway gateway.PaymentGateway
	catalogClient  gateway.CatalogClient
}

func NewOrderCommandService(cmdRepo repo.OrderCommandRepository, inboxRepo repo.InboxRepository, paymentRepo repo.PaymentRepository, paymentGateway gateway.PaymentGateway, catalogClient gateway.CatalogClient) service.OrderCommandService {
	return &orderCommandService{
		cmdRepo:        cmdRepo,
		inboxRepo:      inboxRepo,
		paymentRepo:    paymentRepo,
		paymentGateway: paymentGateway,
		catalogClient:  catalogClient,
	}
}

// ─── USE CASE: Place Order ────────────────────────────────────────────────────

// PlaceOrder สร้าง Order ใหม่ และ raise OrderCreatedEvent เพื่อเริ่ม Saga stock reservation
//
// WHY ใช้ RunInTx ครอบทั้ง CreateOrder + SaveDomainEvents?
//   - Transactional Outbox: Order row และ outbox event ต้องอยู่ใน TX เดียวกัน
//   - ถ้า TX fail → ทั้งคู่ rollback → ไม่มี orphan event ที่ reference order ที่ไม่มีอยู่
//   - ถ้า crash หลัง TX commit → OutboxProcessor จะ retry ส่ง event ให้ใหม่
//
// WHY aggregate-first (UUID domain-generated)?
//   - domain.NewOrder() สร้าง UUID ก่อน DB → PlaceOrder() raise event with correct ID ทันที
//   - ต่างจาก pattern ที่ต้อง "persist ก่อน เพื่อรู้ ID" (เช่น AddVariant ใน product_service)
func (s *orderCommandService) PlaceOrder(ctx context.Context, customerID uint, req *dto.CreateOrderReq) (*dto.OrderRes, error) {
	// ดึง price + product snapshot จาก catalog_service (server-side — ป้องกัน price tampering)
	// WHY loop แยกแทน batch?
	//   - catalog_service ยังไม่มี batch endpoint; ค่าเฉลี่ย เพราะ order มี item ไม่กี่ item (ปกติ 1-5)
	//   - TODO: เพิ่ม GET /catalog/variants/batch?ids=1,2,3 ถ้าต้องการ optimize
	items := mapper.ToOrderItemsDomain(req.Items)
	var priceChanges []domain.PriceChange
	for i, reqItem := range req.Items {
		snap, err := s.catalogClient.GetVariantSnapshot(ctx, reqItem.VariantID)
		if err != nil {
			return nil, fmt.Errorf("cannot fetch variant %d from catalog: %w", reqItem.VariantID, err)
		}
		// WHY เช็คที่นี่? — หน้าเว็บซ่อนของที่ปิดขายได้ แต่กันคนที่หยิบใส่ตะกร้าไว้ก่อน หรือยิง API ตรงไม่ได้
		// WHY ไม่ห่อด้วย %w? — httpcore.HandleError ดูแค่ error ชั้นนอกสุด ถ้าห่อไว้ลูกค้าจะได้ 500 แทน 410
		if !snap.IsSellable {
			return nil, errs.NewProductInactiveError(fmt.Sprintf(
				"%s (%s) is no longer for sale, please remove it from your cart", snap.ProductName, snap.VariantName))
		}
		// WHY เก็บไว้ก่อน ไม่ return ทันที?
		//   - ราคาเปลี่ยนหลายชิ้น → บอกครบในครั้งเดียว ลูกค้าไม่ต้องกดสั่งแล้วโดนปฏิเสธทีละชิ้น
		//   - ชิ้นหลังอาจถูกปิดขาย (410) ซึ่งต้องแก้ก่อน ยืนยันราคาใหม่ไปก็ยังสั่งไม่ได้
		if reqItem.ExpectedPrice != nil && !domain.SamePrice(*reqItem.ExpectedPrice, snap.Price) {
			priceChanges = append(priceChanges, domain.PriceChange{
				VariantID:     reqItem.VariantID,
				ProductName:   snap.ProductName,
				VariantName:   snap.VariantName,
				ExpectedPrice: *reqItem.ExpectedPrice,
				CurrentPrice:  snap.Price,
			})
		}
		items[i].UnitPrice = snap.Price // ราคาจาก catalog เสมอ ไม่ว่า client จะส่งอะไรมา
		items[i].ProductName = snap.ProductName
		items[i].VariantName = snap.VariantName
		items[i].ImageURL = snap.ImageURL
	}
	if len(priceChanges) > 0 {
		return nil, &domain.PriceChangedError{Changes: priceChanges}
	}

	address := mapper.ToShippingAddressDomain(req.ShippingAddress)

	// Factory: validate invariants + สร้าง aggregate พร้อม UUIDs
	order, err := domain.NewOrder(customerID, items, address, req.Note)
	if err != nil {
		// Domain validation error → 400 Bad Request
		return nil, errs.NewValidationError(err.Error())
	}

	// Business action: raise OrderCreatedEvent (triggers Saga)
	// WHY แยก NewOrder จาก PlaceOrder?
	//   - NewOrder = pure factory (safe to call multiple times in test)
	//   - PlaceOrder = one-way action with side effect (raise event) → call once
	order.PlaceOrder()

	// Atomic: save Order + Items + outbox event ใน TX เดียว
	if err := s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		if err := s.cmdRepo.CreateOrder(txCtx, order); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		if err := s.cmdRepo.SaveDomainEvents(txCtx, order); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		return nil
	}); err != nil {
		return nil, err
	}

	return mapper.ToOrderRes(order), nil
}

// ─── USE CASE: Cancel Order (Customer) ───────────────────────────────────────

// CancelOrder ยกเลิก Order โดย customer
//
// WHY ต้อง Load aggregate ก่อน?
//  1. Ownership check: ต้องตรวจว่า order.CustomerID == customerID ก่อน (prevent IDOR)
//  2. Domain method Cancel() enforce state transition invariant
//  3. ถ้า CONFIRMED → domain raise OrderCancelledEvent ใน aggregate
//
// WHY ไม่ do simple targeted UPDATE (SET status=CANCELLED WHERE id=? AND customer_id=?)?
//   - ข้ามไป domain → ไม่มี invariant enforcement (e.g. ถ้า COMPLETED ก็จะถูก cancel ได้)
//   - ไม่มี OrderCancelledEvent → product_service ไม่รู้ว่าต้อง release stock
func (s *orderCommandService) CancelOrder(ctx context.Context, orderID string, customerID uint, reason string) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		order, err := s.cmdRepo.GetOrderByIDForUpdate(txCtx, orderID)
		if err != nil {
			if errors.Is(err, domain.ErrOrderNotFound) {
				return errs.NewNotFoundError(fmt.Sprintf("order %s not found", orderID))
			}
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// Ownership check (domain-level authorization)
		// WHY ทำใน service แทน handler?
		//   - Authorization ที่เกี่ยวกับ aggregate data ควรอยู่ใกล้ data access
		//   - Handler ไม่ควรรู้ว่า Order มี CustomerID (มันแค่ส่ง customerID จาก token)
		if order.CustomerID != customerID {
			return errs.NewForbiddenError("you do not have permission to cancel this order")
		}

		// จ่ายเงินไปแล้ว → จดว่าต้องคืนเงินใน TX เดียวกับการยกเลิก (RefundWorker เป็นคนสั่งคืนจริง)
		if err := s.requestRefundIfPaid(txCtx, order); err != nil {
			return err
		}

		if err := order.Cancel(reason); err != nil {
			if errors.Is(err, domain.ErrOrderAlreadyCancelled) {
				return errs.NewConflictError("order is already cancelled")
			}
			if errors.Is(err, domain.ErrCannotCancelCompletedOrder) {
				return errs.NewForbiddenError("cannot cancel a completed order")
			}
			return errs.NewValidationError(err.Error())
		}

		if err := s.cmdRepo.UpdateOrderStatus(txCtx, order.ID, order.Status); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// SaveDomainEvents จะ save event ลง outbox
		// PENDING → OrderReservationFailedEvent (แจ้งสถานะ), นอกนั้น → OrderCancelledEvent (คืน stock ด้วย)
		if err := s.cmdRepo.SaveDomainEvents(txCtx, order); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}

// ─── USE CASE: Admin Cancel Order ────────────────────────────────────────────

// AdminCancelOrder ยกเลิก Order โดย admin (ไม่มี ownership check)
// WHY แยก AdminCancelOrder จาก CancelOrder?
//   - Admin ไม่มี customerID → ไม่ควรส่ง customerID แปลกๆ เพื่อ bypass ownership
//   - Permission model ชัดเจน: AdminGuard middleware block non-admin ก่อนถึง handler นี้
func (s *orderCommandService) AdminCancelOrder(ctx context.Context, orderID string, reason string) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		order, err := s.cmdRepo.GetOrderByIDForUpdate(txCtx, orderID)
		if err != nil {
			if errors.Is(err, domain.ErrOrderNotFound) {
				return errs.NewNotFoundError(fmt.Sprintf("order %s not found", orderID))
			}
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// จ่ายเงินไปแล้ว → จดว่าต้องคืนเงินใน TX เดียวกับการยกเลิก (RefundWorker เป็นคนสั่งคืนจริง)
		if err := s.requestRefundIfPaid(txCtx, order); err != nil {
			return err
		}

		if err := order.Cancel(reason); err != nil {
			if errors.Is(err, domain.ErrOrderAlreadyCancelled) {
				return errs.NewConflictError("order is already cancelled")
			}
			if errors.Is(err, domain.ErrCannotCancelCompletedOrder) {
				return errs.NewForbiddenError("cannot cancel a completed order")
			}
			return errs.NewValidationError(err.Error())
		}

		if err := s.cmdRepo.UpdateOrderStatus(txCtx, order.ID, order.Status); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if err := s.cmdRepo.SaveDomainEvents(txCtx, order); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}

// ─── USE CASE: Handle Stock Result (Saga Continuation) ───────────────────────

// HandleStockResult ประมวลผล StockReservedEvent จาก product_service
//
// WHY มี Inbox Pattern?
//   - Kafka at-least-once → StockReservedEvent อาจถูกส่งซ้ำ (consumer rebalance)
//   - ถ้าไม่มี inbox → ConfirmOrder ถูกเรียกซ้ำ → domain คืน ErrInvalidOrderTransition → harmless แต่ noisy
//   - With inbox → skip replay cleanly
//
// State machine สำหรับ req.Status:
//
//	"SUCCESS" + PENDING → ConfirmOrder() → CONFIRMED + OrderConfirmedEvent
//	"SUCCESS" + CANCELLED → RequestStockRelease() → CANCELLED + OrderCancelledEvent (undo reserve)
//	"SUCCESS" + CONFIRMED → idempotent skip (already confirmed)
//	"FAILED"  + PENDING → MarkReservationFailed() → CANCELLED (no event)
//	"FAILED"  + CANCELLED → idempotent skip (already cancelled from another path)
//
// WHY "SUCCESS" + CANCELLED → RequestStockRelease?
//   - Race: customer cancels at T1, stock reserves at T2
//   - Order ถูก cancel แล้ว แต่ product_service ไม่รู้ → stock ถูก reserve ค้างอยู่
//   - ต้องส่ง compensation event เพื่อ release stock ที่ reserve ไปโดยไม่จำเป็น
func (s *orderCommandService) HandleStockResult(ctx context.Context, req *dto.HandleStockResultReq) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// Idempotency check (Inbox Pattern)
		processed, err := s.inboxRepo.HasProcessedMessage(txCtx, req.MessageID)
		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		if processed {
			// ถ้าเคย process แล้ว → return nil บอก consumer ว่า "done, don't retry"
			return nil
		}

		// Load Order aggregate (รวม Items เพื่อ RequestStockRelease)
		order, err := s.cmdRepo.GetOrderByIDForUpdate(txCtx, req.OrderID)
		if err != nil {
			if errors.Is(err, domain.ErrOrderNotFound) {
				// Order ไม่มี → อาจถูกลบ (edge case) → log และ skip (idempotent)
				logs.Warn(fmt.Sprintf("HandleStockResult: order %s not found, skipping", req.OrderID))
				return s.saveInboxRecord(txCtx, req.MessageID) // mark processed ป้องกัน retry
			}
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		switch req.Status {
		case "SUCCESS":
			switch order.Status {
			case domain.OrderStatusPending:
				// Normal happy path: reserve สำเร็จ → confirm
				if err := order.ConfirmOrder(); err != nil {
					logs.Error(err)
					return errs.NewUnexpectedError()
				}

			case domain.OrderStatusCancelled:
				// Race condition: order ถูก cancel ก่อน reserve สำเร็จ
				// ต้อง release stock ที่ product_service reserve ไปโดยไม่จำเป็น
				// WHY RequestStockRelease ไม่เปลี่ยน Status?
				//   - Order ยัง CANCELLED อยู่ถูกต้อง แค่ raise compensation event
				order.RequestStockRelease()

			default:
				// CONFIRMED หรือ COMPLETED: idempotent skip (already handled)
				logs.Warn(fmt.Sprintf("HandleStockResult SUCCESS: order %s already in status %s", req.OrderID, order.Status))
			}

		case "FAILED":
			switch order.Status {
			case domain.OrderStatusPending:
				// Reservation ล้มเหลว → cancel order (no stock to release)
				if err := order.MarkReservationFailed(); err != nil {
					logs.Error(err)
					return errs.NewUnexpectedError()
				}

			default:
				// Already cancelled/confirmed from another path → skip
				logs.Warn(fmt.Sprintf("HandleStockResult FAILED: order %s already in status %s", req.OrderID, order.Status))
			}

		default:
			logs.Warn(fmt.Sprintf("HandleStockResult: unknown status %s for order %s", req.Status, req.OrderID))
			// Mark as processed to prevent retry on unknown status
			return s.saveInboxRecord(txCtx, req.MessageID)
		}

		// UpdateOrderStatus (targeted SQL UPDATE)
		if err := s.cmdRepo.UpdateOrderStatus(txCtx, order.ID, order.Status); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// SaveDomainEvents: OrderConfirmedEvent หรือ OrderCancelledEvent (compensation) ถ้ามี
		if err := s.cmdRepo.SaveDomainEvents(txCtx, order); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// Save inbox record: mark message as processed (ป้องกัน duplicate processing)
		return s.saveInboxRecord(txCtx, req.MessageID)
	})
}

// saveInboxRecord helper ที่รวม logic บันทึก inbox record
func (s *orderCommandService) saveInboxRecord(ctx context.Context, messageID string) error {
	inboxEvt := &domain.InboxEvent{
		ID:         messageID,
		ConsumerID: "order_service_stock", // Consumer group identifier สำหรับ scope idempotency
	}
	if err := s.inboxRepo.SaveProcessedMessage(ctx, inboxEvt); err != nil {
		logs.Error(err)
		return errs.NewUnexpectedError()
	}
	return nil
}

// ─── USE CASE: Process Payment ───────────────────────────────────────────────

// ProcessPayment ลูกค้าชำระเงิน (CONFIRMED → PAID หรือ AWAITING_PAYMENT)
//
// Flow:
//  1. TX สั้น: lock order → validate → หา payment เดิม หรือสร้างใหม่ (PENDING)
//  2. ปิด charge เก่าที่ gateway ถ้ามี (นอก TX)
//  3. Call payment gateway (นอก TX)
//  4. TX สั้น: lock order ใหม่ → เช็คว่ายังเป็นรอบของเราอยู่ → update payment + order
//
// WHY call gateway นอก TX?
//   - Stripe HTTP call ใช้เวลา 1-3 วินาที ถ้าอยู่ใน TX จะถือ lock ของ order ค้างไว้ตลอด
//   - แลกกับว่า order/payment เปลี่ยนได้ระหว่างรอ → ข้อ 4 ต้องโหลดใหม่เสมอ ห้ามใช้ตัวที่โหลดไว้ในข้อ 1
func (s *orderCommandService) ProcessPayment(ctx context.Context, orderID string, customerID uint, req *dto.ProcessPaymentReq) (*dto.PaymentRes, error) {
	// 1. Validate + เตรียม payment record
	payment, err := s.preparePayment(ctx, orderID, customerID, req.PaymentMethod)
	if err != nil {
		return nil, err
	}
	previousChargeID := payment.GatewayChargeID

	// 2. ปิด PaymentIntent ตัวเก่าก่อน เพราะข้อ 4 จะเขียน charge ID ใหม่ทับ
	if err := s.releasePreviousCharge(ctx, payment); err != nil {
		return nil, err
	}

	// 3. Call gateway
	chargeResult, err := s.paymentGateway.Charge(ctx, &gateway.ChargeRequest{
		OrderID:    orderID,
		CustomerID: customerID,
		Amount:     payment.Amount,
		Currency:   payment.Currency,
		Token:      req.Token,
		Method:     req.PaymentMethod,
	})
	if err != nil {
		logs.Error(err)
		s.recordChargeFailure(ctx, payment, previousChargeID, err.Error())
		return nil, errs.NewUnexpectedError()
	}

	// 4. บันทึกผล
	switch chargeResult.Status {
	case "SUCCESS":
		return s.recordChargeSuccess(ctx, payment, previousChargeID, chargeResult)
	case "PENDING":
		return s.recordChargePending(ctx, payment, previousChargeID, chargeResult)
	default: // FAILED
		s.recordChargeFailure(ctx, payment, previousChargeID, "charge declined")
		return nil, errs.NewValidationError("payment was declined")
	}
}

// preparePayment ตรวจว่า order พร้อมจ่าย แล้วคืน payment record ที่จะใช้ (ของเดิมหรือสร้างใหม่)
//
// WHY lock order ตอนสร้าง payment?
//   - กดจ่ายสองครั้งพร้อมกัน: ถ้าไม่ lock ทั้งคู่เห็นว่า "ยังไม่มี payment" แล้วสร้างคนละ record
//     → 1 order มี 2 payment ตอนยกเลิกอาจหยิบตัวที่ไม่ได้จ่าย แล้วไม่คืนเงิน
func (s *orderCommandService) preparePayment(ctx context.Context, orderID string, customerID uint, method string) (*domain.Payment, error) {
	var payment *domain.Payment
	err := s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		order, err := s.cmdRepo.GetOrderByIDForUpdate(txCtx, orderID)
		if err != nil {
			if errors.Is(err, domain.ErrOrderNotFound) {
				return errs.NewNotFoundError(fmt.Sprintf("order %s not found", orderID))
			}
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		if order.CustomerID != customerID {
			return errs.NewForbiddenError("you do not have permission to pay for this order")
		}
		// อนุญาตทั้ง CONFIRMED (จ่ายครั้งแรก) และ AWAITING_PAYMENT (กดดู QR ซ้ำ / QR เดิมหมดอายุ)
		if order.Status != domain.OrderStatusConfirmed && order.Status != domain.OrderStatusAwaitingPayment {
			return errs.NewValidationError("order is not ready for payment")
		}

		existing, err := s.paymentRepo.FindByOrderID(txCtx, orderID)
		if err != nil && !errors.Is(err, domain.ErrPaymentNotFound) {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		if existing != nil {
			if existing.Settled() {
				return errs.NewConflictError("order already paid")
			}
			// PENDING/FAILED → ใช้ record เดิม (ขอ QR ใหม่) ให้ 1 order มี payment เดียว
			payment = existing
			payment.PaymentMethod = method
			return nil
		}

		payment = domain.NewPayment(orderID, customerID, order.TotalAmount, "THB", s.paymentGateway.Name(), method)
		if err := s.paymentRepo.Create(txCtx, payment); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return payment, nil
}

// lockForCharge โหลด order (lock) และเช็คว่า payment ยังเป็นตัวที่เราเริ่มทำไว้ตอนต้นหรือไม่
//
// superseded = true เมื่อระหว่างรอ gateway มี request อื่นบันทึก charge ของมันไปแล้ว หรือเงินเข้าแล้ว
// → ห้ามเขียนทับ เพราะ charge ID ใน DB คือทางเดียวที่ webhook ใช้หา payment เจอ
func (s *orderCommandService) lockForCharge(txCtx context.Context, payment *domain.Payment, previousChargeID string) (order *domain.Order, superseded bool, err error) {
	order, err = s.cmdRepo.GetOrderByIDForUpdate(txCtx, payment.OrderID)
	if err != nil {
		return nil, false, err
	}
	current, err := s.paymentRepo.FindByOrderID(txCtx, payment.OrderID)
	if err != nil {
		return nil, false, err
	}
	superseded = current.ID != payment.ID || current.GatewayChargeID != previousChargeID || current.Settled()
	return order, superseded, nil
}

// recordChargeSuccess: gateway ตัดเงินสำเร็จทันที → PAID หรือจดคืนเงินถ้า order ถูกยกเลิกไประหว่างรอ
func (s *orderCommandService) recordChargeSuccess(ctx context.Context, payment *domain.Payment, previousChargeID string, charge *gateway.ChargeResponse) (*dto.PaymentRes, error) {
	var orderGone, superseded bool
	err := s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		var order *domain.Order
		var err error
		order, superseded, err = s.lockForCharge(txCtx, payment, previousChargeID)
		if err != nil || superseded {
			return err
		}

		payment.MarkSuccess(charge.ChargeID)
		if err := order.MarkPaid(); err != nil {
			// order ถูกยกเลิกระหว่างรอ gateway → stock คืนไปแล้ว ห้ามเปลี่ยนเป็น PAID → จดว่าต้องคืนเงิน
			orderGone = true
			payment.MarkRefundPending()
			return s.paymentRepo.UpdateStatus(txCtx, payment)
		}
		if err := s.paymentRepo.UpdateStatus(txCtx, payment); err != nil {
			return err
		}
		if err := s.cmdRepo.UpdateOrderStatus(txCtx, order.ID, order.Status); err != nil {
			return err
		}
		return s.cmdRepo.SaveDomainEvents(txCtx, order)
	})
	if err != nil {
		logs.Error(fmt.Sprintf("Charge %s for order %s succeeded but could not be saved; needs manual reconciliation: %v", charge.ChargeID, payment.OrderID, err))
		return nil, errs.NewUnexpectedError()
	}
	if superseded {
		// WHY คืนเงินตรงนี้เลย ไม่จดให้ RefundWorker?
		//   - payment record ของ order นี้ถูกใช้กับ charge อื่นไปแล้ว ไม่มีที่ให้จดก้อนที่ตัดซ้ำ
		//   - เกิดเฉพาะ gateway ที่ตอบ SUCCESS ทันที (stub) — Stripe ตอบ PENDING เสมอ
		if err := s.paymentGateway.Refund(ctx, charge.ChargeID, 0); err != nil {
			logs.Error(fmt.Sprintf("Duplicate charge %s for order %s could not be refunded; needs manual reconciliation: %v", charge.ChargeID, payment.OrderID, err))
		}
		return nil, errs.NewConflictError("another payment for this order is already in progress")
	}
	if orderGone {
		return nil, errs.NewConflictError("order was cancelled while the payment was processing; the charge will be refunded")
	}
	return mapper.ToPaymentRes(payment), nil
}

// recordChargePending: gateway รอลูกค้าจ่าย (PromptPay QR / บัตรที่ต้องทำ 3DS) → AWAITING_PAYMENT รอ webhook
//
// WHY ต้องบันทึก ChargeID?
//   - webhook มาพร้อม chargeID อย่างเดียว ถ้าไม่บันทึกไว้จะหา payment record ไม่เจอ
func (s *orderCommandService) recordChargePending(ctx context.Context, payment *domain.Payment, previousChargeID string, charge *gateway.ChargeResponse) (*dto.PaymentRes, error) {
	var orderGone, superseded bool
	err := s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		var order *domain.Order
		var err error
		order, superseded, err = s.lockForCharge(txCtx, payment, previousChargeID)
		if err != nil || superseded {
			return err
		}

		payment.GatewayChargeID = charge.ChargeID
		if order.Status != domain.OrderStatusConfirmed && order.Status != domain.OrderStatusAwaitingPayment {
			// WHY ยังเก็บ charge ID ทั้งที่ order ไปแล้ว?
			//   - ถ้าปิด charge ข้างล่างไม่สำเร็จแล้วมีเงินเข้ามา webhook จะยังหาเจอและจดคืนเงินให้
			orderGone = true
			payment.MarkFailed("order was cancelled while the payment was being created")
			return s.paymentRepo.UpdateStatus(txCtx, payment)
		}

		payment.Status = domain.PaymentStatusPending
		payment.FailedReason = "" // เหตุผลของรอบก่อนไม่เกี่ยวกับรอบนี้แล้ว
		if err := s.paymentRepo.UpdateStatus(txCtx, payment); err != nil {
			return err
		}
		// transition CONFIRMED → AWAITING_PAYMENT เฉพาะครั้งแรก (repay = AWAITING_PAYMENT อยู่แล้ว)
		if order.Status == domain.OrderStatusConfirmed {
			if err := order.MarkAwaitingPayment(); err != nil {
				return err
			}
			if err := s.cmdRepo.UpdateOrderStatus(txCtx, order.ID, order.Status); err != nil {
				return err
			}
		}
		// OrderAwaitingPaymentEvent ให้ order_history ตามสถานะทัน (repay ไม่มี event → no-op)
		return s.cmdRepo.SaveDomainEvents(txCtx, order)
	})
	if err != nil || superseded || orderGone {
		if err != nil {
			logs.Error(err)
		}
		// ลูกค้าไม่ได้ QR/client_secret ตัวนี้ไป → ปิดทิ้ง ไม่ให้ค้างจ่ายได้ที่ gateway
		if cancelErr := s.paymentGateway.CancelCharge(ctx, charge.ChargeID); cancelErr != nil {
			logs.Error(fmt.Sprintf("Unused charge %s for order %s could not be cancelled: %v", charge.ChargeID, payment.OrderID, cancelErr))
		}
		switch {
		case superseded:
			return nil, errs.NewConflictError("another payment for this order is already in progress")
		case orderGone && err == nil:
			return nil, errs.NewConflictError("order was cancelled while the payment was being created")
		}
		return nil, errs.NewUnexpectedError()
	}

	// ClientSecret: สำหรับ 3DS modal (บัตร) / QRImageURL: รูป QR ของ PromptPay ที่ frontend แสดงได้เลย
	res := mapper.ToPaymentRes(payment)
	res.ClientSecret = charge.ClientSecret
	res.QRImageURL = charge.QRImageURL
	return res, nil
}

// recordChargeFailure mark payment FAILED ถ้ายังเป็นรอบของเรา (ลูกค้ากดจ่ายใหม่ได้)
// บันทึกไม่ได้ก็แค่ log เพราะ payment ที่ค้าง PENDING กดจ่ายใหม่ได้เหมือนกัน
func (s *orderCommandService) recordChargeFailure(ctx context.Context, payment *domain.Payment, previousChargeID, reason string) {
	err := s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		_, superseded, err := s.lockForCharge(txCtx, payment, previousChargeID)
		if err != nil || superseded {
			return err
		}
		payment.MarkFailed(reason)
		return s.paymentRepo.UpdateStatus(txCtx, payment)
	})
	if err != nil {
		logs.Error(fmt.Sprintf("Could not mark payment %s as failed: %v", payment.ID, err))
	}
}

// releasePreviousCharge ปิด PaymentIntent ตัวเก่าก่อนออกตัวใหม่ตอนลูกค้ากดขอ QR / จ่ายซ้ำ
//
// WHY ต้องปิดตัวเก่า?
//   - repay จะเขียน GatewayChargeID ใหม่ทับตัวเก่า → ระบบไม่รู้จัก PaymentIntent เก่าอีกต่อไป
//   - ถ้าตัวเก่ายังเปิด ลูกค้าสแกน QR เก่า / ใช้ client_secret เก่าจ่ายได้ → webhook หา payment ไม่เจอ
//     → เงินเข้าแต่ไม่มี order ไหนรับรู้
//   - ถ้าลูกค้าจ่ายทั้งสองตัว → โดนตัดเงินสองครั้ง
//
// WHY ถาม status ก่อน cancel และไม่ออกตัวใหม่ถ้าถามไม่ได้?
//   - ตัวเก่าอาจจ่ายสำเร็จไปแล้ว (webhook ยังไม่มา) → ออกตัวใหม่ = เปิดทางให้จ่ายซ้ำ
//   - ถามไม่ได้ = ไม่รู้ความจริง → ปฏิเสธ request นี้ปลอดภัยกว่า ลูกค้ากดใหม่ได้
func (s *orderCommandService) releasePreviousCharge(ctx context.Context, payment *domain.Payment) error {
	if payment.GatewayChargeID == "" {
		return nil
	}
	chargeID := payment.GatewayChargeID

	status, err := s.paymentGateway.GetChargeStatus(ctx, chargeID)
	if err != nil {
		logs.Error(fmt.Sprintf("Repay order %s: cannot check previous charge %s: %v", payment.OrderID, chargeID, err))
		return errs.NewUnexpectedError()
	}

	switch status {
	case gateway.ChargeStatusCanceled:
		return nil
	case gateway.ChargeStatusOpen:
		if err := s.paymentGateway.CancelCharge(ctx, chargeID); err != nil {
			// อาจเพราะลูกค้าเพิ่งจ่ายตัวเก่าสำเร็จพอดี → ห้ามออกตัวใหม่
			logs.Error(fmt.Sprintf("Repay order %s: cannot cancel previous charge %s: %v", payment.OrderID, chargeID, err))
			return errs.NewUnexpectedError()
		}
		return nil
	case gateway.ChargeStatusSucceeded, gateway.ChargeStatusProcessing:
		// เงินเข้าแล้ว/กำลังเข้า → webhook หรือ PaymentTimeoutChecker จะปิด order เป็น PAID เอง
		logs.Warn(fmt.Sprintf("Repay order %s refused: previous charge %s is %s", payment.OrderID, chargeID, status))
		return errs.NewConflictError("payment for this order has already been received and is being processed")
	default:
		logs.Error(fmt.Sprintf("Repay order %s: unknown status %q for previous charge %s", payment.OrderID, status, chargeID))
		return errs.NewUnexpectedError()
	}
}

// ─── USE CASE: Handle Payment Webhook ────────────────────────────────────────

// HandlePaymentWebhook รับ webhook callback จาก payment gateway
// ใช้สำหรับ async payment (PromptPay, bank transfer) ที่ผลลัพธ์มาทีหลัง
func (s *orderCommandService) HandlePaymentWebhook(ctx context.Context, req *dto.PaymentWebhookReq) error {
	// 1. Verify webhook signature
	webhookEvent, err := s.paymentGateway.VerifyWebhook(req.Signature, req.Payload)
	if err != nil {
		// WHY log err ก่อน return?
		//   - สาเหตุที่ verify ไม่ผ่านมีหลายอย่าง (signature ผิด, header หาย, API version ไม่ตรง,
		//     event type ที่ยังไม่รองรับ) แต่ client ได้รับข้อความเดียวกันหมด
		//   - ถ้าไม่ log สาเหตุจริง จะ debug 400 จาก Stripe ไม่ได้เลย
		logs.Error(err)
		return errs.NewValidationError("invalid webhook signature")
	}
	// event ที่ verify ผ่านแต่ไม่เกี่ยวกับเรา (payment_intent.created ฯลฯ) → ตอบ 200 แล้วจบ
	// ห้ามคืน error เพราะจะทำให้ Stripe retry ซ้ำไปเรื่อยๆ โดยไม่มีทางสำเร็จ
	if webhookEvent == nil {
		return nil
	}

	// 2. Find payment by charge ID
	payment, err := s.paymentRepo.FindByGatewayChargeID(ctx, webhookEvent.ChargeID)
	if err != nil {
		if errors.Is(err, domain.ErrPaymentNotFound) {
			// WHY SUCCESS ต้อง log เป็น Error?
			//   - เงินเข้าแล้วแต่หา payment ไม่เจอ = ไม่มีใครดูแลเงินก้อนนี้ ต้องให้คนเห็นแล้วไปตรวจ
			//   - ปกติไม่ควรเกิด: releasePreviousCharge ปิดตัวเก่าก่อนเขียนทับ charge ID เสมอ
			if webhookEvent.Status == "SUCCESS" {
				logs.Error(fmt.Sprintf("Webhook: charge %s (order %s) succeeded but no payment record has this charge ID; needs manual reconciliation",
					webhookEvent.ChargeID, webhookEvent.OrderID))
				return nil
			}
			logs.Warn(fmt.Sprintf("Webhook: payment not found for charge %s, skipping", webhookEvent.ChargeID))
			return nil
		}
		logs.Error(err)
		return errs.NewUnexpectedError()
	}

	// 3. จัดการใน TX เดียว โดย lock order ก่อน แล้วอ่าน payment ใหม่
	//
	// WHY ไม่ใช้ payment ที่อ่านไว้ข้างบน?
	//   - webhook ซ้ำสองตัวมาพร้อมกัน ทั้งคู่อ่านได้ PENDING → ตัวที่สองต้องรอ lock
	//     พอได้ lock แล้วอ่านใหม่จึงเห็นว่าตัวแรกทำไปแล้ว ไม่ส่ง OrderPaidEvent ซ้ำ
	//   - ตัวข้างบนใช้แค่หาว่าเป็นของ order ไหน
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		order, err := s.cmdRepo.GetOrderByIDForUpdate(txCtx, payment.OrderID)
		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		payment, err := s.paymentRepo.FindByGatewayChargeID(txCtx, webhookEvent.ChargeID)
		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		switch webhookEvent.Status {
		case "SUCCESS":
			return s.applyPaymentSucceeded(txCtx, order, payment, webhookEvent.ChargeID)
		case "FAILED":
			return s.applyPaymentFailed(txCtx, payment)
		}
		return nil
	})
}

// applyPaymentSucceeded: gateway ยืนยันว่าเงินเข้าแล้ว → ปิด order เป็น PAID หรือจดคืนเงิน
// ต้องเรียกใน TX ที่ lock order ไว้แล้ว
//
// WHY payment ที่เป็น FAILED ยังต้องทำต่อ?
//   - FAILED ไม่ได้แปลว่าเงินไม่เข้า: timeout checker / payment_failed webhook mark ไปแล้ว
//     แต่ลูกค้ายังใช้ client_secret เดิมจ่ายสำเร็จทีหลังได้ → ถ้าข้าม ลูกค้าเสียเงินฟรี
//
// WHY order CANCELLED → คืนเงิน แทนที่จะชุบกลับเป็น PAID?
//   - OrderCancelledEvent ออกไปแล้ว → stock คืนไปแล้ว ของอาจถูกคนอื่นซื้อไป
//
// WHY แค่จด REFUND_PENDING ไม่สั่งคืนเงินที่นี่?
//   - จดลง DB สำเร็จ = ตอบ 200 ได้เลย RefundWorker ลองซ้ำเองจนสำเร็จ ไม่ต้องหวังให้ Stripe ส่ง webhook ซ้ำ
//   - ไม่ต้องเรียก Stripe ระหว่างถือ lock
func (s *orderCommandService) applyPaymentSucceeded(txCtx context.Context, order *domain.Order, payment *domain.Payment, chargeID string) error {
	if payment.Settled() {
		return nil // webhook ซ้ำ หรือ PaymentTimeoutChecker จัดการไปแล้ว
	}

	switch order.Status {
	case domain.OrderStatusConfirmed, domain.OrderStatusAwaitingPayment:
		if err := order.MarkPaid(); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		if err := s.cmdRepo.UpdateOrderStatus(txCtx, order.ID, order.Status); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		payment.MarkSuccess(chargeID)
		if err := s.paymentRepo.UpdateStatus(txCtx, payment); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		return s.cmdRepo.SaveDomainEvents(txCtx, order)

	case domain.OrderStatusCancelled:
		logs.Warn(fmt.Sprintf("Webhook: charge %s succeeded for CANCELLED order %s; refund requested", chargeID, order.ID))
		payment.MarkSuccess(chargeID)
		payment.MarkRefundPending()
		if err := s.paymentRepo.UpdateStatus(txCtx, payment); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		return nil

	default:
		// PAID ด้วย payment อื่น / COMPLETED / PENDING — ไม่ควรเกิด ต้องให้คนตรวจ
		// WHY ไม่คืน error? — retry กี่รอบผลก็เหมือนเดิม Stripe จะยิงซ้ำไปหลายวันเปล่าๆ
		logs.Error(fmt.Sprintf("Webhook: charge %s succeeded but order %s is %s and payment %s is %s; needs manual reconciliation",
			chargeID, order.ID, order.Status, payment.ID, payment.Status))
		return nil
	}
}

// applyPaymentFailed: gateway แจ้งว่าจ่ายครั้งนี้ไม่ผ่าน (บัตรถูกปฏิเสธ / 3DS ไม่ผ่าน) → payment FAILED
// ต้องเรียกใน TX ที่ lock order ไว้แล้ว
//
// WHY ไม่ยกเลิก order?
//   - บัตรใบนี้ไม่ผ่าน ไม่ได้แปลว่าลูกค้าเลิกซื้อ → ให้ลองบัตรอื่นหรือ PromptPay กับ order เดิมได้ (ProcessPayment)
//   - PaymentIntent ที่ Stripe ก็ยังเปิดรับการจ่ายอยู่ ยกเลิก order ตอนนี้ = เงินเข้ามาทีหลังได้โดยไม่มีของให้
//   - ถ้าไม่จ่ายจริงๆ PaymentTimeoutChecker จะปิด PaymentIntent ยกเลิก order และคืน stock ให้เอง
//     นับจากตอนที่เริ่มรอจ่าย ลองบัตรกี่ใบก็ไม่ต่อเวลา
func (s *orderCommandService) applyPaymentFailed(txCtx context.Context, payment *domain.Payment) error {
	// เงินเข้าไปแล้ว (event มาสลับลำดับ) หรือเคยจดไปแล้ว → ไม่มีอะไรต้องทำ
	if payment.Settled() || payment.Status == domain.PaymentStatusFailed {
		return nil
	}
	payment.MarkFailed("gateway reported failure")
	if err := s.paymentRepo.UpdateStatus(txCtx, payment); err != nil {
		logs.Error(err)
		return errs.NewUnexpectedError()
	}
	return nil
}

// requestRefundIfPaid จดว่าต้องคืนเงิน (REFUND_PENDING) ถ้า order ถูกจ่ายไปแล้ว
// ต้องเรียกใน TX เดียวกับที่ยกเลิก order และ lock order ไว้แล้ว
//
// WHY ไม่สั่งคืนเงินที่ Stripe ตรงนี้เลย?
//   - DB rollback ดึงเงินที่ Stripe คืนไปแล้วกลับมาไม่ได้: ถ้าดับหลัง Stripe คืนเงินแต่ก่อน commit
//     → ลูกค้าได้เงินคืนแล้ว แต่ order ยังเป็น PAID → อาจส่งของฟรี และไม่มีใครมาลองใหม่
//   - จดพร้อมการยกเลิก = สำเร็จทั้งคู่หรือไม่เกิดเลย แล้ว RefundWorker สั่งคืนจนสำเร็จ
//   - Stripe ล่มอยู่ ลูกค้าก็ยังยกเลิกได้
func (s *orderCommandService) requestRefundIfPaid(txCtx context.Context, order *domain.Order) error {
	if order.Status != domain.OrderStatusPaid {
		return nil
	}
	payment, err := s.paymentRepo.FindByOrderID(txCtx, order.ID)
	if err != nil && !errors.Is(err, domain.ErrPaymentNotFound) {
		logs.Error(err)
		return errs.NewUnexpectedError()
	}
	if payment == nil || payment.Status != domain.PaymentStatusSuccess {
		// order PAID แต่ไม่มี payment ที่จ่ายสำเร็จ = ข้อมูลไม่ตรงกัน → ยกเลิกได้ แต่ต้องให้คนตรวจเรื่องเงิน
		logs.Error(fmt.Sprintf("Cancelling PAID order %s but it has no successful payment to refund; needs manual reconciliation", order.ID))
		return nil
	}
	payment.MarkRefundPending()
	if err := s.paymentRepo.UpdateStatus(txCtx, payment); err != nil {
		logs.Error(err)
		return errs.NewUnexpectedError()
	}
	return nil
}
