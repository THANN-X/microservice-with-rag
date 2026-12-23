// WHAT: StripeGateway — implementation ของ PaymentGateway interface โดยใช้ Stripe
//
// WHY Stripe?
//   - รองรับ 135+ สกุลเงิน รวม THB
//   - Test mode ครบ: ใช้ sk_test_... แทน sk_live_... ไม่มีเงินจริงถูกหัก
//   - Stripe.js สร้าง PaymentMethod token จาก frontend → ส่ง token_id มาที่ backend
//     (backend ไม่รับเลขบัตรโดยตรง ลด PCI-DSS scope)
//
// Flow (Credit Card):
//
//	Backend → Charge(method="CREDIT_CARD") → PaymentIntent(pending) → client_secret
//	→ Frontend stripe.confirmCardPayment(client_secret, {card}) → Stripe จัดการ 3DS/OTP เอง
//	→ Stripe webhook payment_intent.succeeded → backend update
//
// Flow (PromptPay):
//
//	Backend → Charge(method="PROMPTPAY") → PaymentIntent(pending)
//	→ Stripe ส่ง QR back → customer scan → Stripe webhook → VerifyWebhook
//
// Test cards (ใช้ใน test mode):
//
//	pm_card_visa                  → SUCCESS ทันที
//	pm_card_visa_debit            → SUCCESS ทันที
//	pm_card_authenticationRequired → ต้องการ 3DS
//	pm_card_chargeDeclined        → FAILED (declined)
package client

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/stripe/stripe-go/v82"
	"github.com/stripe/stripe-go/v82/paymentintent"
	"github.com/stripe/stripe-go/v82/paymentmethod"
	striprefund "github.com/stripe/stripe-go/v82/refund"
	"github.com/stripe/stripe-go/v82/webhook"

	gateway "order_service/internal/core/port/gateway"
)

// StripeGateway implements gateway.PaymentGateway โดยใช้ Stripe PaymentIntents API
type StripeGateway struct {
	secretKey     string
	webhookSecret string
}

// NewStripeGateway สร้าง StripeGateway และ set global stripe.Key
//
// secretKey     — ได้จาก Stripe Dashboard → Developers → API keys
//
//	Test mode: sk_test_xxxx   (ไม่มีเงินจริงถูกหัก)
//	Live mode: sk_live_xxxx   (production เท่านั้น)
//
// webhookSecret — ได้จาก Stripe Dashboard → Developers → Webhooks → Signing secret
//
//	ใช้ verify ว่า webhook request มาจาก Stripe จริง (HMAC-SHA256)
func NewStripeGateway(secretKey, webhookSecret string) gateway.PaymentGateway {
	stripe.Key = secretKey
	return &StripeGateway{
		secretKey:     secretKey,
		webhookSecret: webhookSecret,
	}
}

func (g *StripeGateway) Name() string { return "STRIPE" }

// toSatang แปลงบาทเป็นสตางค์ (หน่วยที่ Stripe รับ)
// WHY ต้องปัดเศษ? float เก็บ 19.99 ไม่ตรงเป๊ะ: 19.99*100 = 1998.9999… → int64() ตัดทิ้งเหลือ 1998
func toSatang(baht float64) int64 {
	return int64(math.Round(baht * 100))
}

// Charge สร้าง Stripe PaymentIntent
//
// Credit Card (req.Method != "PROMPTPAY"):
//
//	สร้าง PaymentIntent (ไม่ confirm, ไม่ต้องการ token) → return PENDING + ClientSecret
//	Frontend ใช้ stripe.confirmCardPayment(clientSecret, {card}) → Stripe จัดการ 3DS/OTP เอง
//
// PromptPay (req.Method == "PROMPTPAY"):
//
//	ไม่ต้องการ token จาก frontend
//	สร้าง PaymentIntent with payment_method_types:["promptpay"], ไม่ confirm
//	return PENDING + ClientSecret → frontend ใช้ stripe.confirmPromptPayPayment(clientSecret) → QR
func (g *StripeGateway) Charge(ctx context.Context, req *gateway.ChargeRequest) (*gateway.ChargeResponse, error) {
	amountSatang := toSatang(req.Amount)

	if req.Method == "PROMPTPAY" {
		return g.chargePromptPay(amountSatang, req)
	}
	return g.chargeCard(amountSatang, req)
}

// chargeCard สร้าง PaymentIntent สำหรับบัตรเครดิต/เดบิต (ไม่ confirm — รอ frontend)
//
// WHY ไม่ Confirm ทันที?
//   - บัตรส่วนใหญ่ต้องการ 3D Secure (SCA) → Stripe.js ต้องจัดการ popup OTP ฝั่ง client
//   - ถ้า Confirm ฝั่ง server โดยไม่มี return_url → บัตร 3DS จะ fail ทันที
//   - Flow ที่ถูกต้อง: backend คืน client_secret → frontend confirmCardPayment() → 3DS handled
func (g *StripeGateway) chargeCard(amountSatang int64, req *gateway.ChargeRequest) (*gateway.ChargeResponse, error) {
	params := &stripe.PaymentIntentParams{
		Amount:             stripe.Int64(amountSatang),
		Currency:           stripe.String(strings.ToLower(req.Currency)),
		PaymentMethodTypes: []*string{stripe.String("card")},
		Metadata: map[string]string{
			"order_id":    req.OrderID,
			"customer_id": fmt.Sprintf("%d", req.CustomerID),
			"method":      req.Method,
		},
	}

	pi, err := paymentintent.New(params)
	if err != nil {
		if stripeErr, ok := err.(*stripe.Error); ok {
			return nil, fmt.Errorf("stripe charge failed [%s]: %s", stripeErr.Code, stripeErr.Msg)
		}
		return nil, fmt.Errorf("stripe charge failed: %w", err)
	}

	// PaymentIntent เพิ่งสร้าง → status = "requires_payment_method"
	// Frontend จะ confirmCardPayment() → status เปลี่ยนเป็น "requires_action" (3DS) หรือ "succeeded"
	return &gateway.ChargeResponse{
		ChargeID:     pi.ID,
		Status:       "PENDING",
		ClientSecret: pi.ClientSecret,
	}, nil
}

// chargePromptPay สร้าง PaymentIntent สำหรับ PromptPay + confirm ทันที → ได้ QR URL
//
// WHY confirm ที่ backend แทน frontend?
//   - PromptPay ไม่ต้องการ 3DS / user-input — สร้าง PM ได้โดยตรงที่ server
//   - หลีกเลี่ยง error "payment method of type promptpay was expected" จาก frontend
//   - frontend แค่รับ QR URL ไปแสดง ไม่ต้องรู้จัก Stripe.js PromptPay API
//
// Flow:
//  1. สร้าง PromptPay PaymentMethod
//  2. สร้าง + confirm PaymentIntent พร้อม PM → status = "requires_action"
//  3. ดึง QR URL จาก next_action.promptpay_display_qr_code.image_url_png
func (g *StripeGateway) chargePromptPay(amountSatang int64, req *gateway.ChargeRequest) (*gateway.ChargeResponse, error) {
	// 1. สร้าง PromptPay PaymentMethod
	// WHY ต้องใส่ BillingDetails.Email? — Stripe กำหนด billing_details[email] เป็น required
	//   ใช้ placeholder email เพราะ PromptPay ไม่ส่ง email จริงๆ ให้ลูกค้า
	pm, err := paymentmethod.New(&stripe.PaymentMethodParams{
		Type: stripe.String("promptpay"),
		BillingDetails: &stripe.PaymentMethodBillingDetailsParams{
			Email: stripe.String(fmt.Sprintf("customer_%d@checkout.local", req.CustomerID)),
		},
	})
	if err != nil {
		if stripeErr, ok := err.(*stripe.Error); ok {
			return nil, fmt.Errorf("stripe create promptpay pm failed [%s]: %s", stripeErr.Code, stripeErr.Msg)
		}
		return nil, fmt.Errorf("stripe create promptpay pm failed: %w", err)
	}

	// 2. สร้าง + confirm PaymentIntent
	// WHY ต้องมี ReturnURL? — Stripe กำหนดให้ redirect-based payment ต้องมี return_url
	//   ใช้ placeholder เพราะ QR flow ไม่ได้ redirect browser จริงๆ (ลูกค้า scan ด้วยมือถือ)
	params := &stripe.PaymentIntentParams{
		Amount:             stripe.Int64(amountSatang),
		Currency:           stripe.String(strings.ToLower(req.Currency)),
		PaymentMethod:      stripe.String(pm.ID),
		PaymentMethodTypes: []*string{stripe.String("promptpay")},
		Confirm:            stripe.Bool(true),
		ReturnURL:          stripe.String("https://placeholder.example.com/payment-complete"),
		Metadata: map[string]string{
			"order_id":    req.OrderID,
			"customer_id": fmt.Sprintf("%d", req.CustomerID),
			"method":      "PROMPTPAY",
		},
	}

	pi, err := paymentintent.New(params)
	if err != nil {
		if stripeErr, ok := err.(*stripe.Error); ok {
			return nil, fmt.Errorf("stripe promptpay failed [%s]: %s", stripeErr.Code, stripeErr.Msg)
		}
		return nil, fmt.Errorf("stripe promptpay failed: %w", err)
	}

	// 3. ดึง QR URL จาก next_action
	var qrURL string
	if pi.NextAction != nil && pi.NextAction.PromptPayDisplayQRCode != nil {
		qrURL = pi.NextAction.PromptPayDisplayQRCode.ImageURLPNG
	}

	return &gateway.ChargeResponse{
		ChargeID:     pi.ID,
		Status:       "PENDING",
		ClientSecret: pi.ClientSecret,
		QRImageURL:   qrURL,
	}, nil
}

// VerifyWebhook ตรวจสอบ Stripe-Signature header และ parse event
//
// WHY ต้อง verify signature ก่อน parse?
//   - ป้องกัน attacker ส่ง fake webhook มาบอกว่า "order XXX จ่ายแล้ว"
//   - Stripe sign payload ด้วย HMAC-SHA256 + webhookSecret
//   - webhook.ConstructEvent verify และ return parsed Event
//
// signature — ค่าจาก HTTP Header "Stripe-Signature"
// payload   — raw request body (ต้องเป็น raw bytes ก่อน JSON parse)
func (g *StripeGateway) VerifyWebhook(signature string, payload []byte) (*gateway.WebhookEvent, error) {
	// WHY IgnoreAPIVersionMismatch?
	//   - ConstructEvent เช็ค release train ของ API version ด้วย: stripe-go v82 = "basil"
	//     แต่บัญชี Stripe ที่ตั้งค่าใหม่ส่ง event เป็น "dahlia" → reject ทุก event
	//   - เราอ่านจาก event แค่ PaymentIntent.ID กับ metadata["order_id"] ซึ่งไม่เปลี่ยนข้าม train
	//     → ปิดการเช็คได้ปลอดภัย (signature ยังถูก verify เหมือนเดิมทุกประการ)
	//   - ถ้าอนาคตอัป stripe-go ให้ตรง train ของบัญชีแล้ว จะเอา option นี้ออกก็ได้
	event, err := webhook.ConstructEventWithOptions(payload, signature, g.webhookSecret,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		return nil, fmt.Errorf("webhook signature verification failed: %w", err)
	}

	switch event.Type {
	case "payment_intent.succeeded":
		var pi stripe.PaymentIntent
		if err := json.Unmarshal(event.Data.Raw, &pi); err != nil {
			return nil, fmt.Errorf("failed to parse payment_intent: %w", err)
		}
		return &gateway.WebhookEvent{
			ChargeID: pi.ID,
			OrderID:  pi.Metadata["order_id"],
			Status:   "SUCCESS",
		}, nil

	case "payment_intent.payment_failed":
		var pi stripe.PaymentIntent
		if err := json.Unmarshal(event.Data.Raw, &pi); err != nil {
			return nil, fmt.Errorf("failed to parse payment_intent: %w", err)
		}
		return &gateway.WebhookEvent{
			ChargeID: pi.ID,
			OrderID:  pi.Metadata["order_id"],
			Status:   "FAILED",
		}, nil

	default:
		// event type ที่เราไม่สนใจ (payment_intent.created, charge.updated, ฯลฯ)
		//
		// WHY (nil, nil) ไม่ใช่ error?
		//   - signature ผ่านแล้ว = เป็น request จาก Stripe จริง ไม่ใช่ของปลอม → ไม่ใช่ความผิดพลาด
		//   - ถ้าคืน error → handler ตอบ 400 → Stripe มองว่า delivery ล้มเหลว แล้ว retry
		//     ด้วย exponential backoff นานหลายวัน ทั้งที่ retry ไปกี่รอบก็ได้ผลเดิม
		//   - endpoint จริงใน Dashboard จะได้รับ event หลายสิบชนิด ถ้าตอบ 400 หมด
		//     dashboard จะขึ้นสถานะ endpoint ล้มเหลวและอาจถูก auto-disable
		//   - caller ต้องเช็ค nil แล้วตอบ 200 (ดู HandlePaymentWebhook)
		return nil, nil
	}
}

// Refund คืนเงิน full หรือ partial amount ผ่าน Stripe Refunds API
//
// chargeID — PaymentIntent ID (pi_xxxx) ที่ได้จาก Charge()
// amount   — จำนวนที่ refund (บาท); ถ้า 0 → full refund
//
// WHY ไม่ตั้ง idempotency key คงที่ต่อ charge?
//   - Stripe จำคำตอบแรกของ key ไว้ (รวม error 500) อย่างน้อย 24 ชม. → สั่งซ้ำด้วย key เดิมได้ error เดิม
//     worker ลองใหม่กี่รอบก็ไม่สำเร็จ
//   - คืนเต็มจำนวนซ้ำไม่ทำให้เงินออกสองรอบอยู่แล้ว: Stripe ตอบ charge_already_refunded
//   - network retry ภายใน request เดียวกัน stripe-go ใส่ key สุ่มให้เอง
func (g *StripeGateway) Refund(ctx context.Context, chargeID string, amount float64) error {
	params := &stripe.RefundParams{
		// PaymentIntent แทน Charge เพราะเราสร้าง PaymentIntent (ไม่ใช่ legacy Charge object)
		PaymentIntent: stripe.String(chargeID),
	}
	params.Context = ctx
	if amount > 0 {
		params.Amount = stripe.Int64(toSatang(amount))
	}

	refund, err := striprefund.New(params)
	if err != nil {
		if stripeErr, ok := err.(*stripe.Error); ok {
			// WHY ถือว่า charge_already_refunded สำเร็จ?
			//   - refund แล้วแต่ DB update ล้ม → webhook/caller retry มาสั่ง refund ซ้ำ
			//   - ถ้าคืน error ทุกครั้ง → retry วนไม่จบ ทั้งที่เงินคืนลูกค้าไปแล้ว
			if stripeErr.Code == stripe.ErrorCodeChargeAlreadyRefunded {
				return nil
			}
			return fmt.Errorf("stripe refund failed [%s]: %s", stripeErr.Code, stripeErr.Msg)
		}
		return fmt.Errorf("stripe refund failed: %w", err)
	}
	// pending / requires_action = Stripe รับคำสั่งแล้ว กำลังดำเนินการ → ถือว่าสั่งสำเร็จ
	if refund.Status == stripe.RefundStatusFailed || refund.Status == stripe.RefundStatusCanceled {
		return fmt.Errorf("stripe refund %s is %s (%s)", refund.ID, refund.Status, refund.FailureReason)
	}
	return nil
}

// GetChargeStatus ดึง PaymentIntent จาก Stripe แล้วแปลง status เป็นค่ากลางของ port
func (g *StripeGateway) GetChargeStatus(ctx context.Context, chargeID string) (gateway.ChargeStatus, error) {
	params := &stripe.PaymentIntentParams{}
	params.Context = ctx
	pi, err := paymentintent.Get(chargeID, params)
	if err != nil {
		if stripeErr, ok := err.(*stripe.Error); ok {
			return "", fmt.Errorf("stripe get payment intent failed [%s]: %s", stripeErr.Code, stripeErr.Msg)
		}
		return "", fmt.Errorf("stripe get payment intent failed: %w", err)
	}

	switch pi.Status {
	case stripe.PaymentIntentStatusSucceeded:
		return gateway.ChargeStatusSucceeded, nil
	case stripe.PaymentIntentStatusProcessing:
		return gateway.ChargeStatusProcessing, nil
	case stripe.PaymentIntentStatusCanceled:
		return gateway.ChargeStatusCanceled, nil
	default:
		// requires_payment_method / requires_confirmation / requires_action / requires_capture
		// = ยังไม่ได้เงิน แต่ client_secret ยังใช้จ่ายต่อได้ → ต้อง cancel ก่อนยกเลิก order
		return gateway.ChargeStatusOpen, nil
	}
}

// CancelCharge ยกเลิก PaymentIntent → client_secret เดิมจะ confirm ไม่ได้อีก
//
// WHY ไม่กลืน error payment_intent_unexpected_state?
//   - Stripe คืน error นี้ทั้งกรณี "cancel ไปแล้ว" และ "เพิ่งจ่ายสำเร็จ" แยกจาก code ไม่ได้
//   - คืน error ให้ caller ข้าม order นี้ไปก่อน รอบหน้า GetChargeStatus จะบอกความจริงเอง
func (g *StripeGateway) CancelCharge(ctx context.Context, chargeID string) error {
	params := &stripe.PaymentIntentCancelParams{
		CancellationReason: stripe.String(string(stripe.PaymentIntentCancellationReasonAbandoned)),
	}
	params.Context = ctx
	if _, err := paymentintent.Cancel(chargeID, params); err != nil {
		if stripeErr, ok := err.(*stripe.Error); ok {
			return fmt.Errorf("stripe cancel payment intent failed [%s]: %s", stripeErr.Code, stripeErr.Msg)
		}
		return fmt.Errorf("stripe cancel payment intent failed: %w", err)
	}
	return nil
}
