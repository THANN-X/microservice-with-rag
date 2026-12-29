// WHAT: Domain-level sentinel errors สำหรับ order_service
// WHY: แยก error ที่ domain กำหนด ออกจาก infrastructure error
//   - Service layer ใช้ errors.Is() เพื่อแปล domain error → HTTP error code ที่เหมาะสม
//   - ป้องกัน magic string ("order not found") กระจายในโค้ด
package domain

import (
	"errors"
	"math"
)

var (
	// Aggregate not found
	ErrOrderNotFound = errors.New("order not found")

	// State transition violations (Invariant #5)
	ErrInvalidOrderTransition    = errors.New("invalid order state transition")
	ErrOrderAlreadyCancelled     = errors.New("order is already cancelled")
	ErrCannotCancelCompletedOrder = errors.New("cannot cancel a completed order")

	// Factory method validation (Invariants #1-#3)
	ErrInvalidCustomer  = errors.New("invalid customer ID")
	ErrEmptyOrderItems  = errors.New("order must have at least one item")
	ErrInvalidQuantity  = errors.New("item quantity must be greater than 0")
	ErrInvalidPrice     = errors.New("item unit price must be greater than 0")

	// Access control
	ErrUnauthorized = errors.New("you do not own this order")

	// Generic DB-level
	ErrNoDataModified = errors.New("no data was modified")
	ErrInternal       = errors.New("internal error")

	// Payment
	ErrPaymentAlreadyExists = errors.New("payment already exists for this order")
	ErrPaymentNotFound      = errors.New("payment not found")
)

// PriceChange คือสินค้า 1 ชิ้นที่ราคาบนหน้าจอลูกค้าไม่ตรงกับราคา catalog ตอนกดสั่ง
type PriceChange struct {
	VariantID     uint
	ProductName   string
	VariantName   string
	ExpectedPrice float64 // ราคาที่ลูกค้าเห็น
	CurrentPrice  float64 // ราคาที่จะคิดเงินจริง
}

// PriceChangedError: ไม่สร้าง order เพราะลูกค้ายังไม่เคยเห็นราคาที่จะถูกคิด
// WHY เป็น struct แทน sentinel? — หน้าเว็บต้องรู้ว่าชิ้นไหนเปลี่ยนเป็นเท่าไร ถึงจะให้ลูกค้ายืนยันใหม่ได้
type PriceChangedError struct {
	Changes []PriceChange
}

func (e *PriceChangedError) Error() string {
	return "some prices have changed, please review them before ordering"
}

// SamePrice เทียบราคาที่ระดับสตางค์
// WHY ไม่ใช้ == ? — ราคาเป็น float64: 19.99 ที่ผ่านการคำนวณมาอาจเป็น 19.990000000000002 ซึ่งไม่ใช่ราคาเปลี่ยน
func SamePrice(a, b float64) bool {
	return math.Round(a*100) == math.Round(b*100)
}
