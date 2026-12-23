// WHAT: PaymentGateway interface — กำหนด contract ที่ payment logic ใช้
//
// WHY ใช้ interface แทนเรียก Stripe/Omise ตรงๆ?
//   - ทดสอบได้: unit test ใช้ StubPaymentGateway, ไม่ต้องมี API key หรือ internet
//   - Swap ได้: เปลี่ยนจาก Omise เป็น Stripe → แก้แค่ implementation ไม่แตะ business logic
//   - Clean Architecture: core domain ไม่รู้จัก "Stripe" — รู้จักแค่ PaymentGateway
//
// Implementations:
//   - StripeGateway  → adapter/client/stripe_payment_gateway.go  (credit card + PromptPay QR)
//   - StubPaymentGateway → adapter/client/payment_gateway_c.go  (dev/test, always SUCCESS)
package gateway

import "context"

// ChargeRequest ข้อมูลที่ส่งไปให้ gateway เพื่อ charge เงิน
type ChargeRequest struct {
	OrderID    string
	CustomerID uint
	Amount     float64
	Currency   string
	// Token คือ tokenized card จาก frontend (Stripe.js / Omise.js)
	// WHY ใช้ token แทนเลขบัตร?
	//   - PCI-DSS compliance: server ไม่รับเลขบัตรโดยตรง → ลด scope ของ audit
	//   - frontend ส่งเลขบัตรไปที่ gateway โดยตรง → gateway คืน one-time token มาให้ backend
	Token  string
	Method string // เช่น "CREDIT_CARD", "PROMPTPAY"
}

// ChargeResponse ผลลัพธ์จาก gateway หลัง charge
type ChargeResponse struct {
	ChargeID string
	// Status มี 3 ค่า:
	//   "SUCCESS" — จ่ายสำเร็จทันที (บัตรเครดิต)
	//   "PENDING" — รอลูกค้าชำระ (PromptPay / bank transfer) → รอ webhook callback
	//   "FAILED"  — gateway ปฏิเสธ (เงินไม่พอ, บัตรหมดอายุ)
	Status string
	// ClientSecret คือ Stripe PaymentIntent client_secret
	// WHY ต้องส่งไป frontend?
	//   - 3DS: frontend เรียก stripe.confirmCardPayment(clientSecret) เพื่อแสดง 3DS modal
	//   - Credit card: ไม่ต้องใช้ clientSecret ถ้า succeed ทันที
	ClientSecret string
	// QRImageURL คือ URL รูป QR Code สำหรับ PromptPay
	// WHY backend ดึงแทน frontend?
	//   - PromptPay ไม่ต้องการ 3DS/user-input → confirm ที่ backend ได้เลย
	//   - frontend แค่แสดงรูป ไม่ต้องรู้จัก Stripe.js PromptPay API
	QRImageURL string
}

// WebhookEvent ข้อมูลที่ gateway ส่งมาใน callback (async payment เช่น PromptPay)
type WebhookEvent struct {
	ChargeID string `json:"charge_id"`
	OrderID  string `json:"order_id"`
	Status   string `json:"status"`
}

type PaymentGateway interface {
	// Name ชื่อ gateway ที่บันทึกลง payment record เช่น "STRIPE" หรือ "STUB"
	// WHY? ดูจาก DB แล้วต้องรู้ว่าเงินก้อนนี้ผ่าน Stripe จริงหรือของจำลอง (ใช้ตอนตรวจยอดและคืนเงิน)
	Name() string

	Charge(ctx context.Context, req *ChargeRequest) (*ChargeResponse, error)

	// VerifyWebhook ตรวจสอบ signature ก่อน parse payload
	// WHY ต้อง verify signature?
	//   - ป้องกัน attacker ที่ส่ง fake webhook มาบอกว่า "order XXX จ่ายแล้ว"
	//   - gateway จะ sign payload ด้วย HMAC/RSA → เราต้อง verify ด้วย secret key
	//
	// Return contract — มี 3 กรณี:
	//   (event, nil) — verify ผ่าน และเป็น event ที่ต้องประมวลผล
	//   (nil, nil)   — verify ผ่าน แต่เป็น event type ที่ไม่เกี่ยวข้อง → caller ต้องตอบ 200 เฉยๆ
	//   (nil, err)   — verify ไม่ผ่าน (signature ผิด/หาย) → caller ตอบ 4xx
	VerifyWebhook(signature string, payload []byte) (*WebhookEvent, error)

	// Refund สั่งคืนเงิน (amount 0 = คืนเต็มจำนวนที่ตัดจริง)
	//
	// contract: สั่งคืนเต็มจำนวนซ้ำต้องปลอดภัย — คืนไปแล้วให้ตอบ nil ไม่ใช่ error
	// WHY? RefundWorker สั่งซ้ำได้ถ้าดับหลัง gateway คืนเงินแต่ก่อนจดลง DB
	Refund(ctx context.Context, chargeID string, amount float64) error

	// GetChargeStatus ถามสถานะล่าสุดของ charge (Stripe: PaymentIntent) จาก gateway โดยตรง
	// WHY ต้องถาม gateway ทั้งที่มี webhook?
	//   - webhook อาจมาช้า หาย หรือถูก reject (เช่น STRIPE_WEBHOOK_SECRET ผิด, endpoint ล่ม)
	//   - ก่อนตัดสินใจ cancel order ที่ค้างจ่าย ต้องรู้ "ความจริง" ที่ gateway ไม่ใช่เดาจาก DB
	GetChargeStatus(ctx context.Context, chargeID string) (ChargeStatus, error)

	// CancelCharge ยกเลิก charge ที่ยังไม่สำเร็จ เพื่อให้ client_secret เดิมจ่ายต่อไม่ได้อีก
	// คืน error ถ้า gateway ไม่ยอม (เช่น ลูกค้าเพิ่งจ่ายสำเร็จระหว่างนั้น) → caller ต้องไม่ cancel order
	CancelCharge(ctx context.Context, chargeID string) error
}

// ChargeStatus สถานะของ charge ที่ gateway เห็น — แปลงจากค่าเฉพาะของแต่ละ gateway
// WHY ไม่ส่ง string ของ Stripe ตรงๆ?
//   - core ไม่ควรรู้จัก "requires_payment_method" ฯลฯ ของ Stripe (Clean Architecture)
//   - caller สนแค่ 4 กรณีนี้ในการตัดสินใจ cancel / reconcile
type ChargeStatus string

const (
	// ChargeStatusSucceeded — เงินเข้าแล้ว ห้าม cancel order เด็ดขาด
	ChargeStatusSucceeded ChargeStatus = "SUCCEEDED"
	// ChargeStatusProcessing — gateway กำลังประมวลผล ยังไม่รู้ผล → รอรอบหน้า
	ChargeStatusProcessing ChargeStatus = "PROCESSING"
	// ChargeStatusCanceled — ถูกยกเลิกที่ gateway แล้ว จ่ายต่อไม่ได้
	ChargeStatusCanceled ChargeStatus = "CANCELED"
	// ChargeStatusOpen — ยังไม่ได้เงิน แต่ลูกค้ายังจ่ายต่อได้ (Stripe: requires_*)
	ChargeStatusOpen ChargeStatus = "OPEN"
)
