package command

import (
	"context"
	"encoding/json"
	"errors"
	"errs"
	"events"
	"fmt"
	"logs"
	"product_service/internal/core/domain"
	repo "product_service/internal/core/port/repo"
	service "product_service/internal/core/port/service"
	dto "product_service/internal/core/port/service/dto"
	"product_service/internal/core/port/service/mapper"
	"slices"
	"time"
)

// productCommandService ประกอบด้วย 3 repositories เพราะแต่ละตัวมี responsibility ต่างกัน:
//   - cmdRepo    : เขียน/อ่าน Product aggregate (primary data store)
//   - outboxRepo : บันทึก domain events ลง outbox table (Transactional Outbox Pattern)
//   - inboxRepo  : ตรวจสอบ/บันทึก processed message IDs (Idempotency / Inbox Pattern)
//
// WHY แยกออกเป็น 3 แทนที่จะเป็น repo เดียว → separation of concern + testability
type productCommandService struct {
	cmdRepo    repo.ProductCommandRepository
	outboxRepo repo.OutboxRepository
	inboxRepo  repo.InboxRepository
}

func NewProductCommandService(cmdRepo repo.ProductCommandRepository, outboxRepo repo.OutboxRepository, inboxRepo repo.InboxRepository) service.ProductCommandService {
	return &productCommandService{
		cmdRepo:    cmdRepo,
		outboxRepo: outboxRepo,
		inboxRepo:  inboxRepo}
}

// USE CASE: Create Product (Transactional Outbox Pattern)

// WHY ใช้ RunInTx?
//   - CreateProduct + SaveDomainEvents (outbox) ต้องทำใน transaction เดียวกัน
//   - ถ้า save product สำเร็จแต่ outbox ล้ม → event หาย downstream service ไม่รู้ว่ามีสินค้าใหม่
//   - Transactional Outbox การันตี At-Least-Once delivery
func (s *productCommandService) CreateProduct(ctx context.Context, userID uint, req *dto.CreateProductReq) error {
	// Map Request to Domain Model
	variants := mapper.ToDomain_Variants(req.Variants)
	categories := mapper.ToDomain_Categories(req.CategoryIDs)

	// Create Domain Model
	newProduct, err := domain.NewProduct(
		req.Name,
		req.Description,
		req.ImageURLs,
		variants,
		categories,
	)

	if err != nil {
		return errs.NewValidationError(err.Error()) // ถ้าผิดกฎ พ่นกลับไปหา Client
	}

	// Trigger Business Logic
	newProduct.MarkAsCreated(userID)

	// Transactional Outbox: save the product and its domain event atomically
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// Repo assigns the auto-increment ID back into newProduct after insert
		if err := s.cmdRepo.CreateProduct(txCtx, newProduct); err != nil {
			logs.Error(err)
			return conflictOrUnexpected(err, "SKU already used by an existing variant")
		}

		return nil
	})
}

// USE CASE: Update Product General Info (Admin)
//
// WHAT: update name, description, categories ของ Product
// WHY Load ก่อน update (Load-Modify-Save pattern)?
//  1. ได้ 404 ทันทีถ้า product ไม่มี (แทน silent 0 rows affected)
//  2. Domain method UpdateInfo() enforce business rule (e.g. name ไม่เป็น empty)
//  3. โครงสร้าง events จาก domain object ได้ถูกต้อง
func (s *productCommandService) UpdateProductGeneralInfo(ctx context.Context, userID uint, req *dto.UpdateProductGeneralInfoReq) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// Load Aggregate Root
		product, err := s.cmdRepo.GetProductByID(txCtx, req.ProductID)

		if err != nil {
			logs.Error(err)
			return errs.NewConflictError("failed to get product for update")
		}

		if product == nil {
			return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", req.ProductID))
		}

		if err = product.UpdateInfo(req.Name, req.Description); err != nil {
			return errs.NewValidationError(err.Error())
		}

		newCategories := make([]domain.Category, len(req.CategoryIDs))
		for i, id := range req.CategoryIDs {
			newCategories[i] = domain.Category{ID: id}
		}

		product.Categories = newCategories
		product.UpdatedBy = userID

		// แจ้ง catalog read model ให้ resync category list (ใช้ filter สินค้าตาม category)
		product.RaiseCategoriesUpdated()

		if err = s.cmdRepo.UpdateProductInfo(txCtx, product); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if err = s.cmdRepo.SaveDomainEvents(txCtx, product); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}

// USE CASE: Update Variant Price (Admin)
//
// WHAT: เปลี่ยน price ของ variant หนึ่งตัวผ่าน Product aggregate
// WHY เลือกเปลี่ยนผ่าน Aggregate Root แทนที่จะผ่าน Variant โดยตรง?
//   - Domain method UpdateVariantPrice() validate (newPrice >= 0)
//   - Raise ProductPriceChangedEvent เพื่อ downstream รู้ (e.g. Cart update price)
//   - การันตีว่า VariantID อยู่ใน ProductID ที่ระบุจริง (ownership check)
func (s *productCommandService) UpdateVariantPrice(ctx context.Context, userID uint, req *dto.UpdateVariantPriceReq) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// Load Aggregate Root
		product, err := s.cmdRepo.GetProductByID(txCtx, req.ProductID)

		if err != nil {
			logs.Error(err)
			return errs.NewConflictError("failed to get product for update")
		}

		if product == nil {
			return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", req.ProductID))
		}

		if err := product.UpdateVariantPrice(req.VariantID, req.NewPrice); err != nil {
			return errs.NewValidationError(err.Error())
		}

		// เขียนแค่ราคา: variant ที่โหลดมาอาจเก่าไปแล้ว ถ้าเขียนทั้งแถวจะทับสิ่งที่คนอื่นแก้
		if err := s.cmdRepo.UpdateVariantPrice(txCtx, req.ProductID, req.VariantID, req.NewPrice, userID); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if err = s.cmdRepo.SaveDomainEvents(txCtx, product); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}

// USE CASE: Delete Product (Admin)
//
// WHAT: Soft delete โดย set DeletedAt = NOW()
// WHY Load ก่อนลบ?
//  1. ใช้ aggregate state ในการ raise ProductDeletedEvent → domain event ตำเหน่งได้
//  2. ได้ 404 ถ้า product ไม่มี (GORM Delete ผ่าน RowsAffected=0 ไม่ error)
func (s *productCommandService) DeleteProduct(ctx context.Context, userID uint, productID uint) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// Load before delete to capture aggregate state for the domain event
		product, err := s.cmdRepo.GetProductByID(txCtx, productID)
		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}
		if product == nil {
			return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", productID))
		}

		// Domain Logic (Mark Deleted & raise domain event)
		product.MarkAsDeleted(userID)

		// Soft Delete in DB — repo auto-saves domain events (same as CreateProduct)
		if err := s.cmdRepo.DeleteProduct(txCtx, product); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}

// USE CASE: Add Variant (Admin)
//
// WHAT: เพิ่ม Variant ใหม่ (e.g. สีโทนใหม่) เข้าไปใน Product ที่มีอยู่แล้ว
// WHY ต้อง persist variant ก่อนแล้วค่อย raise domain event?
//   - ProductVariantAddedEvent ต้องมี VariantID จริง (DB auto-increment)
//   - AddVariant repo assign ID กลับ → จึงส่งเข้า AddNewVariant() หลัง
func (s *productCommandService) AddVariant(ctx context.Context, userID uint, req *dto.AddVariantReq) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		if err := s.cmdRepo.LockVariantOptions(txCtx, req.ProductID); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// Load Aggregate Root
		product, err := s.cmdRepo.GetProductByID(txCtx, req.ProductID)

		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if product == nil {
			return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", req.ProductID))
		}

		attr := make([]domain.VariantAttribute, len(req.AttributeValueIDs))
		for i, a := range req.AttributeValueIDs {
			attr[i] = domain.VariantAttribute{
				ID: a,
			}
		}

		if clash := product.ActiveVariantWithOptions(attr); clash != nil {
			return sameOptionsConflict(clash)
		}

		// AttributeValueIDs are linked via the join table in the entity layer
		newVariant := domain.ProductVariant{
			ProductID:   req.ProductID,
			Sku:         req.Sku,
			NameVariant: req.Name,
			Price:       req.Price,
			Stock:       req.Stock,
			IsActive:    true,
			Attributes:  attr,
		}

		// Persist first to obtain the DB-assigned ID before raising the domain event
		if err := s.cmdRepo.AddVariant(txCtx, &newVariant); err != nil {
			logs.Error(err)
			return conflictOrUnexpected(err, "SKU \""+req.Sku+"\" is already used by another variant")
		}

		// Call Domain Logic (เพื่อสร้าง Event)
		// ส่ง newVariant ที่มี ID แล้วเข้าไป
		product.AddNewVariant(newVariant)
		product.UpdatedBy = userID

		//(Optional) ถ้า Business ต้องการให้ Product.UpdatedAt เปลี่ยนด้วย
		// ให้สร้าง func เล็กๆ ใน Repo ชื่อ TouchProduct(id) เพื่ออัปเดตแค่ field นี้ field เดียว
		// s.cmdRepo.TouchProduct(txCtx, product.ID)

		// Save Outbox
		// ฟังก์ชัน saveOutboxEvent ใน Repo จะดึง event จาก product.PopDomainEvents() มา save ลง outbox table
		if err := s.cmdRepo.SaveDomainEvents(txCtx, product); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}

// USE CASE: Set Product Active/Inactive (Admin)
// ทำไมถึงไม่ใช้ RunInTx?
//   - เป็น single UPDATE แค่ 1 statement ไม่มี domain event ที่ต้องเขียน outbox
//   - ใช้ RunInTx จะเพิ่ม overhead โดยไม่จำเป็น
//
// WHY ไม่ Load product ก่อน?
//   - SetProductActive ใน repo เช็ค RowsAffected == 0 แล้วคืน ErrRecordNotFound เองอยู่แล้ว
//   - Load whole aggregate (พร้อม Variants/Categories) แค่เพื่อเช็ค existence นั้นเปลืองโดยไม่จำเป็น
func (s *productCommandService) SetProductActive(ctx context.Context, userID uint, productID uint, active bool) error {
	// WHY RunInTx? — ต้อง UPDATE is_active + เขียน outbox event ใน atomic boundary เดียวกัน
	//   เพื่อให้ catalog (read model) รู้ว่าสินค้าถูกซ่อน/แสดง → ไม่งั้น catalog ยังโชว์สินค้าที่ถูกซ่อน
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		if err := s.cmdRepo.SetProductActive(txCtx, productID, active); err != nil {
			if errors.Is(err, domain.ErrRecordNotFound) {
				return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", productID))
			}
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		evt := &events.ProductActiveChangedEvent{
			ProductID:  productID,
			IsActive:   active,
			OccurredAt: time.Now(),
		}
		return s.saveProductEvent(txCtx, productID, evt)
	})
}

// saveProductEvent marshal domain event แล้วเขียนลง outbox topic "product.events"
// โดยใช้ AggregateID = productID → การันตี ordering ต่อสินค้าใน Kafka partition เดียว (catalog consume)
func (s *productCommandService) saveProductEvent(ctx context.Context, productID uint, evt events.DomainEvent) error {
	payloadBytes, err := json.Marshal(evt)
	if err != nil {
		logs.Error(err)
		return errs.NewUnexpectedError()
	}

	outboxMessage := domain.NewOutboxMessage(
		"product.events",
		fmt.Sprintf("%d", productID),
		"PRODUCT",
		evt.EventName(),
		string(payloadBytes),
	)

	if err := s.outboxRepo.Save(ctx, outboxMessage); err != nil {
		logs.Error(err)
		return errs.NewUnexpectedError()
	}
	return nil
}

// USE CASE: Set Variant Active/Inactive (Admin)
// ตรวจสอบ variant ownership ผ่าน product aggregate
// เพื่อป้องกัน admin toggle variant ของ product อื่นโดยใช้ known variantID
func (s *productCommandService) SetVariantActive(ctx context.Context, userID uint, productID uint, variantID uint, active bool) error {
	// UPDATE is_active + outbox event ใน atomic boundary เดียว → catalog sync สถานะ variant
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		if err := s.cmdRepo.LockVariantOptions(txCtx, productID); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// Load aggregate root เพื่อ verify ทั้ง product และ variant ownership
		product, err := s.cmdRepo.GetProductByID(txCtx, productID)
		if err != nil {
			if errors.Is(err, domain.ErrRecordNotFound) {
				return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", productID))
			}
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// Check variant belongs to this product (domain-level ownership guard)
		i := slices.IndexFunc(product.Variants, func(v domain.ProductVariant) bool { return v.ID == variantID })
		if i < 0 {
			return errs.NewNotFoundError(fmt.Sprintf("variant with ID %d not found in product %d", variantID, productID))
		}

		// เปิดขายกลับมาก็ทำให้ตัวเลือกซ้ำได้ เช่น ปิด M ตัวเก่า เพิ่ม M ตัวใหม่ แล้วเปิดตัวเก่าอีกที
		// เช็คเฉพาะตัวที่ปิดอยู่ ข้อมูลเก่าที่ซ้ำอยู่ก่อนแล้วจะได้ไม่ติด error ทั้งที่ไม่มีอะไรเปลี่ยน
		if v := product.Variants[i]; active && !v.IsActive {
			if clash := product.ActiveVariantWithOptions(v.Attributes); clash != nil {
				return sameOptionsConflict(clash)
			}
		}

		if err := s.cmdRepo.SetVariantActive(txCtx, variantID, active); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		evt := &events.ProductVariantActiveChangedEvent{
			ProductID:  productID,
			VariantID:  variantID,
			IsActive:   active,
			OccurredAt: time.Now(),
		}
		return s.saveProductEvent(txCtx, productID, evt)
	})
}

func sameOptionsConflict(clash *domain.ProductVariant) error {
	return errs.NewConflictError(fmt.Sprintf("active variant %q (SKU %q) already has the same options", clash.NameVariant, clash.Sku))
}

// USE CASE: AdjustStock (Admin)
//
// WHAT: ตั้ง stock เป็นค่า absolute (ไม่ใช่ delta +/-)
// เหมาะกับ: stock take (นับของจริงแล้ว set ตรงๆ), damage write-off
//
// WHY absolute แทน delta?
//   - Stock take คือการ "นับของจริงแล้วตั้งค่าตรงๆ" ไม่ใช่บวกลบ
//   - e.g. นับได้ 48 ชิ้น → set stock = 48 โดยไม่ต้องรู้ว่าก่อนหน้าเป็นเท่าไร
//
// TODO: ถ้าต้องการ delta (+/-qty) ให้แยกเป็น use case ใหม่ เพราะ semantic ต่างกัน
func (s *productCommandService) AdjustStock(ctx context.Context, userID uint, req *dto.AdjustStockReq) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// Load Product
		product, err := s.cmdRepo.GetProductByID(txCtx, req.ProductID)
		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if product == nil {
			return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", req.ProductID))
		}

		if err := product.AdjustStock(req.VariantID, req.NewStock, req.Reason, userID); err != nil {
			return errs.NewValidationError(err.Error())
		}

		if err := s.cmdRepo.UpdateStock(txCtx, req.VariantID, req.NewStock); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if err := s.cmdRepo.SaveDomainEvents(txCtx, product); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		// emit StockUpdatedEvent (absolute) → catalog sync stock ผ่าน event กลางตัวเดียว
		stockEvt := &events.StockUpdatedEvent{
			ProductID:  req.ProductID,
			VariantID:  req.VariantID,
			NewStock:   req.NewStock,
			OccurredAt: time.Now(),
		}
		if err := s.saveProductEvent(txCtx, req.ProductID, stockEvt); err != nil {
			return err
		}

		return nil
	})
}

// USE CASE: Reserve Stock (Consumer Side / Saga Step)
//
// WHAT: ตัด stock สำหรับสินค้าใน Order ที่เพิ่งสร้าง
// WHY ใช้ Inbox Pattern?
//   - Kafka at-least-once → OrderCreated อาจถูกส่งซ้ำ
//   - ถ้าไม่บล็อค stock จะติดลบสองเท่า
//
// WHY ใช้ DB-level atomic update (DecreaseStock) แทน domain CheckStockAvailability?
//   - concurrent orders เข้ามาพร้อมกัน → in-memory check จะ race condition
//   - SQL `WHERE stock >= qty` atomic เห็น 0 rows = ไม่พอส่ง InsufficientStockError
func (s *productCommandService) ReserveStock(ctx context.Context, req *dto.ReserveStockReq) error {
	// WHY แยก tx สำหรับ success vs insufficient stock ออกจากกัน?
	//   - Success path: DecreaseStock หลายรายการใน TX เดียว — ถ้าล้มต้อง rollback ทั้งหมด
	//   - Insufficient stock: ไม่มีอะไรต้อง rollback (ไม่ได้ตัด stock เลย) แต่ต้องส่ง FAILED event
	//     ใน TX ใหม่เพื่อ close Saga → order_service รับแล้ว cancel order
	//   - ถ้ารวม TX เดียว: FAILED event อาจถูก rollback ไปพร้อมกัน → Saga ค้าง

	txErr := s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		// Idempotency Check (Inbox)
		// ตรวจสอบว่า MessageID นี้เคยถูก process สำเร็จไปหรือยัง
		processed, err := s.inboxRepo.HasProcessedMessage(txCtx, req.MessageID)

		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if processed {
			// ถ้าทำไปแล้ว ให้ return nil เพื่อบอก Consumer ว่า "จบงานได้เลย ไม่ต้อง retry"
			return nil
		}

		// Atomically decrement stock; DecreaseStock enforces stock >= qty at the DB level
		for _, item := range req.Items {
			// DecreaseStock จะเช็ค stock >= qty ให้เองใน Repo (Atomic Update)
			// WHY return ErrNoDataModified as-is (ไม่ wrap)?
			//   - Caller ด้านนอก TX จะ errors.Is() เพื่อแยก "stock ไม่พอ" ออกจาก transient errors
			//   - ถ้า wrap เป็น AppError ตรงนี้ → errors.Is จะพลาด sentinel
			if err = s.cmdRepo.DecreaseStock(txCtx, item.VariantID, item.Qty); err != nil {

				if errors.Is(err, domain.ErrNoDataModified) {
					logs.Error("Failed to decrease stock: variant not found or stock insufficient")
					// WHY return domain.ErrNoDataModified แทน errs.NewInsufficientStockError?
					//   - เราต้องการให้ TX rollback (stock ไม่ถูกตัด) แล้วส่งสัญญาณออกนอกว่า "ไม่พอ"
					//   - errs.AppError ไม่ผ่าน errors.Is ด้านนอกได้ (ไม่ใช่ sentinel)
					return domain.ErrNoDataModified
				}

				logs.Error(err)
				return errs.NewUnexpectedError()
			}
		}

		// หลังตัด stock สำเร็จทุก item → emit StockUpdatedEvent (absolute) ต่อ variant
		// เพื่อให้ catalog (read model) ลด stock บนหน้าเว็บตามจริง (key=ProductID → ordering ต่อสินค้า)
		for _, item := range req.Items {
			productID, newStock, err := s.cmdRepo.GetVariantStockInfo(txCtx, item.VariantID)
			if err != nil {
				logs.Error(err)
				return errs.NewUnexpectedError()
			}
			stockEvt := &events.StockUpdatedEvent{
				ProductID:  productID,
				VariantID:  item.VariantID,
				NewStock:   newStock,
				OccurredAt: time.Now(),
			}
			if err := s.saveProductEvent(txCtx, productID, stockEvt); err != nil {
				return err
			}
		}

		eventItems := make([]events.ReservedItem, len(req.Items))
		for i, item := range req.Items {
			eventItems[i] = events.ReservedItem{
				VariantID: item.VariantID,
				Qty:       item.Qty,
			}
		}

		/*Save Outbox (Manual Construction)
		เราทำที่ Service เพราะต้องการรวมผลลัพธ์ว่า "Order นี้จองสำเร็จแล้ว" เป็น 1 Event */
		evt := &events.StockReservedEvent{
			OrderID:    req.OrderID,   // ส่งกลับไปบอกว่า Order ไหนสำเร็จ
			MessageID:  req.MessageID, // Ref กลับไปหา Saga
			Status:     "SUCCESS",     // บอกผลลัพธ์
			Items:      eventItems,    // แนบรายการไปด้วย (เผื่อใช้)
			OccurredAt: time.Now(),
		}

		payloadBytes, err := json.Marshal(evt)

		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		/* สร้าง Event Object
		AggregateID: ใช้ req.MessageID เพื่อผูกกลับไปหา Order Saga เดิม หรือใช้ ProductID ถ้าอยาก tracking รายตัว (แต่เคสนี้มาเป็น list ใช้ OrderID/MessageID เหมาะกว่า) */

		outboxMessage := domain.NewOutboxMessage(
			"stock.events",
			fmt.Sprintf("order-%s", req.OrderID), // AggregateID (Ref กลับไปหา Saga/Order)
			"STOCK",                              // AggregateType
			evt.EventName(),                      // EventType (Success)
			string(payloadBytes),
		)

		if err = s.outboxRepo.Save(txCtx, outboxMessage); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		inboxEvent := &domain.InboxEvent{
			ID:         req.MessageID,
			ConsumerID: "product_service_stock", // ระบุชื่อ Consumer Group
		}

		if err = s.inboxRepo.SaveProcessedMessage(txCtx, inboxEvent); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})

	// WHAT: Insufficient stock path — Saga must be closed gracefully
	// WHY แยก TX ใหม่?
	//   - TX แรก rollback ไปแล้ว (DecreaseStock ไม่สำเร็จ) — ไม่มี side effects ค้างอยู่
	//   - ต้องส่ง StockReservedEvent{Status:"FAILED"} ใน TX ใหม่ เพื่อให้ Outbox ส่งต่อ Kafka
	//   - ถ้าไม่ส่ง FAILED event → order_service ไม่รู้ว่า stock ไม่พอ → Order ค้างเป็น PENDING ตลอดไป
	//   - Return nil หลังจากส่ง FAILED event เพื่อบอก Kafka consumer ว่า "ประมวลผลเสร็จแล้ว อย่า retry"
	if errors.Is(txErr, domain.ErrNoDataModified) {
		return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
			failedEvt := &events.StockReservedEvent{
				OrderID:    req.OrderID,
				MessageID:  req.MessageID,
				Status:     "FAILED", // Saga signal → order_service จะ cancel order
				Items:      nil,
				OccurredAt: time.Now(),
			}

			payloadBytes, err := json.Marshal(failedEvt)
			if err != nil {
				logs.Error(err)
				return errs.NewUnexpectedError()
			}

			outboxMessage := domain.NewOutboxMessage(
				"stock.events",
				fmt.Sprintf("order-%s", req.OrderID),
				"STOCK",
				failedEvt.EventName(),
				string(payloadBytes),
			)

			if err = s.outboxRepo.Save(txCtx, outboxMessage); err != nil {
				logs.Error(err)
				return errs.NewUnexpectedError()
			}

			// WHY บันทึก inbox ใน FAILED path ด้วย?
			//   - ป้องกัน duplicate processing ถ้า Kafka ส่ง OrderCreated ซ้ำ
			//   - ครั้งถัดไปจะเห็น processed=true → return nil โดยไม่ต้อง re-run TX ใดๆ
			inboxEvent := &domain.InboxEvent{
				ID:         req.MessageID,
				ConsumerID: "product_service_stock",
			}
			if err = s.inboxRepo.SaveProcessedMessage(txCtx, inboxEvent); err != nil {
				logs.Error(err)
				return errs.NewUnexpectedError()
			}

			logs.Info(fmt.Sprintf("Stock insufficient for order %s — sent FAILED StockReservedEvent to close Saga", req.OrderID))
			return nil
		})
	}

	return txErr
}

// USE CASE: Release Stock (Compensating Transaction / Saga Rollback)
//
// WHAT: คืน stock กลับเมื่อ Order ถูก Cancel หรือ Payment ล้มเหลว
// WHY ต้องเป็น compensating transaction?
//   - ระบบนี้ใช้ Choreography Saga ในการจัดการ distributed transaction
//   - ถ้า Payment ล้ม Order Service จะส่ง OrderCancelled event มา
//   - Product Service รับ event แล้วต้องคืน stock ที่จองไว้กลับ
//   - Inbox Pattern ป้องกัน ReleaseStock ทำซ้ำ (เหตุ Kafka อาจส่ง event ซ้ำ)
func (s *productCommandService) ReleaseStock(ctx context.Context, req *dto.ReserveStockReq) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		/*Idempotency Check (Inbox Pattern)
		เราต้องเช็ค MessageID ของ Event Cancel/Release นี้ (ไม่ใช่ MessageID ตอนจอง คนละ ID กัน) */
		processed, err := s.inboxRepo.HasProcessedMessage(txCtx, req.MessageID)

		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if processed {
			return nil
		}

		for _, item := range req.Items {
			if err = s.cmdRepo.IncreaseStock(txCtx, item.VariantID, item.Qty); err != nil {

				if errors.Is(err, domain.ErrNoDataModified) {
					logs.Error("Failed to increase stock: variant not found")
					return errs.NewInsufficientStockError("failed to release stock")
				}

				logs.Error(err)
				return errs.NewUnexpectedError()
			}
		}

		// หลังคืน stock สำเร็จ → emit StockUpdatedEvent (absolute) ต่อ variant → catalog เพิ่ม stock กลับ
		for _, item := range req.Items {
			productID, newStock, err := s.cmdRepo.GetVariantStockInfo(txCtx, item.VariantID)
			if err != nil {
				logs.Error(err)
				return errs.NewUnexpectedError()
			}
			stockEvt := &events.StockUpdatedEvent{
				ProductID:  productID,
				VariantID:  item.VariantID,
				NewStock:   newStock,
				OccurredAt: time.Now(),
			}
			if err := s.saveProductEvent(txCtx, productID, stockEvt); err != nil {
				return err
			}
		}

		eventItems := make([]events.ReservedItem, len(req.Items))

		for i, item := range req.Items {
			eventItems[i] = events.ReservedItem{
				VariantID: item.VariantID,
				Qty:       item.Qty,
			}
		}

		evt := &events.StockReleasedEvent{
			OrderID:    req.OrderID,
			MessageID:  req.MessageID,
			Status:     "SUCCESS",
			Items:      eventItems,
			OccurredAt: time.Now(),
		}

		payloadBytes, err := json.Marshal(evt)

		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		outboxMessage := domain.NewOutboxMessage(
			"stock.events",  // Topic
			req.MessageID,   // AggregateID
			"STOCK",         // AggregateType
			evt.EventName(), // EventType (Compensate Success)
			string(payloadBytes),
		)

		if err = s.outboxRepo.Save(txCtx, outboxMessage); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		inboxEvent := &domain.InboxEvent{
			ID:         req.MessageID,
			ConsumerID: "product_service_stock",
		}

		err = s.inboxRepo.SaveProcessedMessage(txCtx, inboxEvent)

		if err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}

// USE CASE: Update Product Images (Admin)
//
// WHAT: แทนที่ image list ระดับ Product ทั้งหมดด้วยชุดใหม่
// WHY Load-Modify-Save?
//   - ใช้ pattern เดียวกับ UpdateProductGeneralInfo เพื่อความ consistent
//   - Domain method บังคับผ่าน aggregate root เหมือนเดิม
func (s *productCommandService) UpdateProductImages(ctx context.Context, userID uint, req *dto.UpdateProductImagesReq) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		product, err := s.cmdRepo.GetProductByID(txCtx, req.ProductID)
		if err != nil {
			logs.Error(err)
			return errs.NewConflictError("failed to get product for update")
		}
		if product == nil {
			return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", req.ProductID))
		}

		product.UpdateProductImages(req.ImageURLs, userID)

		if err = s.cmdRepo.UpdateProductImages(txCtx, req.ProductID, req.ImageURLs, userID); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if err = s.cmdRepo.SaveDomainEvents(txCtx, product); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}

// USE CASE: Update Variant Images (Admin)
//
// WHAT: แทนที่ image list ของ Variant ที่ระบุด้วยชุดใหม่
// WHY ผ่าน Aggregate Root?
//   - ตรวจสอบ variant ownership (variant ต้องอยู่ใน product ที่ระบุ)
//   - Domain method UpdateVariantImages() คืน ErrRecordNotFound ถ้า variant ไม่ตรงกับ product
func (s *productCommandService) UpdateVariantImages(ctx context.Context, userID uint, req *dto.UpdateVariantImagesReq) error {
	return s.cmdRepo.RunInTx(ctx, func(txCtx context.Context) error {
		product, err := s.cmdRepo.GetProductByID(txCtx, req.ProductID)
		if err != nil {
			logs.Error(err)
			return errs.NewConflictError("failed to get product for update")
		}
		if product == nil {
			return errs.NewNotFoundError(fmt.Sprintf("product with ID %d not found", req.ProductID))
		}

		if err = product.UpdateVariantImages(req.VariantID, req.ImageURLs, userID); err != nil {
			return errs.NewNotFoundError(fmt.Sprintf("variant with ID %d not found in product %d", req.VariantID, req.ProductID))
		}

		if err = s.cmdRepo.UpdateVariantImages(txCtx, req.ProductID, req.VariantID, req.ImageURLs, userID); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		if err = s.cmdRepo.SaveDomainEvents(txCtx, product); err != nil {
			logs.Error(err)
			return errs.NewUnexpectedError()
		}

		return nil
	})
}
