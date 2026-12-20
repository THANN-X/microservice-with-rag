// WHAT: Test suite สำหรับ StripeGateway
//
// ─── Credit Card Flow (ใหม่ — 3DS-compatible) ──────────────────────────────
// backend ไม่ confirm PaymentIntent เอง → คืน client_secret → frontend ทำ confirmCardPayment()
// ดังนั้น test ฝั่ง backend ตรวจได้แค่:
//   - PaymentIntent ถูกสร้างสำเร็จ (ChargeID มี prefix pi_)
//   - Status == "PENDING" (ยังรอ frontend confirm)
//   - ClientSecret ไม่ว่าง (frontend ต้องใช้ค่านี้)
//
// การทดสอบ decline / 3DS ทำได้ที่ frontend เท่านั้น ด้วย Stripe test cards:
//   4242 4242 4242 4242 → SUCCESS ทันที
//   4000 0027 6000 3184 → ต้องการ 3DS (PENDING → popup OTP)
//   4000 0000 0000 9995 → insufficient funds (FAILED)
//
// ─── Refund Test ─────────────────────────────────────────────────────────────
// ไม่สามารถ Refund PaymentIntent ที่ยังไม่ confirmed ได้
// test นี้จึงต้อง confirm PI โดยตรงผ่าน Stripe API (ใช้ test pm_card_visa)
// ก่อนแล้วค่อย test Refund — แยก concern ชัดเจน
//
// การรัน test:
//   STRIPE_TEST_KEY=sk_test_xxxx go test ./internal/adapter/client/... -v -run TestStripe
//
// ถ้าไม่มี STRIPE_TEST_KEY → test จะ skip อัตโนมัติ (ไม่ fail CI ถ้ายังไม่มี key)
package client_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stripe/stripe-go/v82"
	"github.com/stripe/stripe-go/v82/paymentintent"

	"order_service/internal/adapter/client"
	gateway "order_service/internal/core/port/gateway"
)

// getTestGateway สร้าง StripeGateway จาก STRIPE_TEST_KEY env var
// skip test ถ้าไม่มี key (เหมาะกับ CI ที่ยังไม่ได้ configure)
func getTestGateway(t *testing.T) gateway.PaymentGateway {
	t.Helper()
	key := os.Getenv("STRIPE_TEST_KEY")
	if key == "" {
		t.Skip("STRIPE_TEST_KEY not set — skipping Stripe integration test")
	}
	// webhookSecret ใช้ค่าว่างใน unit test (ไม่มีการทดสอบ webhook ใน test นี้)
	return client.NewStripeGateway(key, "")
}

// initTestStripeKey set stripe.Key สำหรับ helper ที่เรียก Stripe API โดยตรง
func initTestStripeKey(t *testing.T) {
	t.Helper()
	key := os.Getenv("STRIPE_TEST_KEY")
	if key == "" {
		t.Skip("STRIPE_TEST_KEY not set — skipping Stripe integration test")
	}
	stripe.Key = key
}

// TestStripeCharge_CreditCard_ReturnsPendingWithSecret ตรวจว่า Charge() สร้าง PaymentIntent
// และคืน PENDING + ClientSecret (frontend จะเป็นผู้ confirm + จัดการ 3DS เอง)
func TestStripeCharge_CreditCard_ReturnsPendingWithSecret(t *testing.T) {
	gw := getTestGateway(t)

	req := &gateway.ChargeRequest{
		OrderID:    "order-test-001",
		CustomerID: 1,
		Amount:     100.00, // 100 บาท
		Currency:   "THB",
		Token:      "",     // ไม่ต้องการ token — frontend จะ confirm ด้วย CardElement
		Method:     "CREDIT_CARD",
	}

	res, err := gw.Charge(context.Background(), req)
	if err != nil {
		t.Fatalf("Charge() error = %v", err)
	}

	if !strings.HasPrefix(res.ChargeID, "pi_") {
		t.Errorf("ChargeID = %q, want prefix pi_", res.ChargeID)
	}
	if res.Status != "PENDING" {
		t.Errorf("Status = %q, want PENDING (frontend ยังไม่ confirm)", res.Status)
	}
	if res.ClientSecret == "" {
		t.Error("ClientSecret must not be empty — frontend ต้องการ secret นี้เพื่อ confirmCardPayment()")
	}

	t.Logf("ChargeID: %s | Status: %s | ClientSecret prefix: %s...", res.ChargeID, res.Status, res.ClientSecret[:20])
}

// TestStripeCharge_PromptPay_ReturnsPendingWithSecret ตรวจ PromptPay flow (ไม่เปลี่ยน)
func TestStripeCharge_PromptPay_ReturnsPendingWithSecret(t *testing.T) {
	gw := getTestGateway(t)

	req := &gateway.ChargeRequest{
		OrderID:    "order-test-promptpay-001",
		CustomerID: 1,
		Amount:     100.00,
		Currency:   "THB",
		Token:      "",
		Method:     "PROMPTPAY",
	}

	res, err := gw.Charge(context.Background(), req)
	if err != nil {
		t.Fatalf("Charge() error = %v", err)
	}

	if !strings.HasPrefix(res.ChargeID, "pi_") {
		t.Errorf("ChargeID = %q, want prefix pi_", res.ChargeID)
	}
	if res.Status != "PENDING" {
		t.Errorf("Status = %q, want PENDING", res.Status)
	}
	if res.ClientSecret == "" {
		t.Error("ClientSecret must not be empty")
	}

	t.Logf("PromptPay ChargeID: %s | ClientSecret prefix: %s...", res.ChargeID, res.ClientSecret[:20])
}

// TestStripeRefund_Full ทดสอบ full refund
//
// WHY ต้อง confirm PI โดยตรง?
//   - Refund ทำได้เฉพาะ PaymentIntent ที่ status == "succeeded"
//   - Charge() ใหม่คืน PENDING (รอ frontend confirm) → refund ทันทีไม่ได้
//   - ใน test เราจึง confirm PI ด้วย Stripe API โดยตรง (ใช้ test PM pm_card_visa)
func TestStripeRefund_Full(t *testing.T) {
	initTestStripeKey(t)
	gw := getTestGateway(t)

	// Step 1: สร้าง PaymentIntent ผ่าน gateway
	chargeRes, err := gw.Charge(context.Background(), &gateway.ChargeRequest{
		OrderID:    "order-test-refund-001",
		CustomerID: 1,
		Amount:     250.00,
		Currency:   "THB",
		Method:     "CREDIT_CARD",
	})
	if err != nil {
		t.Fatalf("Charge() error = %v", err)
	}

	// Step 2: Confirm PaymentIntent โดยตรงผ่าน Stripe API (simulate frontend confirmCardPayment)
	// WHY pm_card_visa? — test PaymentMethod ID ที่ Stripe กำหนดไว้สำหรับ test mode
	confirmedPI, err := paymentintent.Confirm(chargeRes.ChargeID, &stripe.PaymentIntentConfirmParams{
		PaymentMethod: stripe.String("pm_card_visa"),
		ReturnURL:     stripe.String("https://example.com/return"),
	})
	if err != nil {
		t.Fatalf("paymentintent.Confirm() error = %v", err)
	}
	if confirmedPI.Status != stripe.PaymentIntentStatusSucceeded {
		t.Fatalf("PI status = %s, want succeeded", confirmedPI.Status)
	}
	t.Logf("PI confirmed: %s (status: %s)", confirmedPI.ID, confirmedPI.Status)

	// Step 3: Full refund ผ่าน gateway
	err = gw.Refund(context.Background(), chargeRes.ChargeID, 0)
	if err != nil {
		t.Fatalf("Refund() error = %v", err)
	}
	t.Logf("Full refund successful for %s", chargeRes.ChargeID)
}

// TestStripeRefund_Partial ทดสอบ partial refund
func TestStripeRefund_Partial(t *testing.T) {
	initTestStripeKey(t)
	gw := getTestGateway(t)

	chargeRes, err := gw.Charge(context.Background(), &gateway.ChargeRequest{
		OrderID:    "order-test-partial-refund",
		CustomerID: 1,
		Amount:     500.00,
		Currency:   "THB",
		Method:     "CREDIT_CARD",
	})
	if err != nil {
		t.Fatalf("Charge() error = %v", err)
	}

	_, err = paymentintent.Confirm(chargeRes.ChargeID, &stripe.PaymentIntentConfirmParams{
		PaymentMethod: stripe.String("pm_card_visa"),
		ReturnURL:     stripe.String("https://example.com/return"),
	})
	if err != nil {
		t.Fatalf("paymentintent.Confirm() error = %v", err)
	}

	// Partial refund 200 บาท
	err = gw.Refund(context.Background(), chargeRes.ChargeID, 200.00)
	if err != nil {
		t.Fatalf("Partial Refund() error = %v", err)
	}
	t.Logf("Partial refund (200 THB) successful for %s", chargeRes.ChargeID)
}

// TestStripeCharge_MetadataContainsOrderID ตรวจว่า metadata order_id ถูก set ถูกต้อง
// (สำคัญ: webhook ใช้ metadata["order_id"] เพื่อ link กลับ order)
func TestStripeCharge_MetadataContainsOrderID(t *testing.T) {
	initTestStripeKey(t)

	orderID := "order-meta-check-001"
	stripe.Key = os.Getenv("STRIPE_TEST_KEY")

	// สร้าง PI โดยตรงเพื่อตรวจ metadata
	gw := getTestGateway(t)
	res, err := gw.Charge(context.Background(), &gateway.ChargeRequest{
		OrderID:    orderID,
		CustomerID: 42,
		Amount:     99.00,
		Currency:   "THB",
		Method:     "CREDIT_CARD",
	})
	if err != nil {
		t.Fatalf("Charge() error = %v", err)
	}

	// ดึง PI จาก Stripe เพื่อตรวจ metadata
	pi, err := paymentintent.Get(res.ChargeID, nil)
	if err != nil {
		t.Fatalf("paymentintent.Get() error = %v", err)
	}

	if pi.Metadata["order_id"] != orderID {
		t.Errorf("metadata[order_id] = %q, want %q", pi.Metadata["order_id"], orderID)
	}
	if pi.Metadata["customer_id"] != fmt.Sprintf("%d", 42) {
		t.Errorf("metadata[customer_id] = %q, want %q", pi.Metadata["customer_id"], "42")
	}
	t.Logf("Metadata verified: order_id=%s, customer_id=%s", pi.Metadata["order_id"], pi.Metadata["customer_id"])
}

// ─── GetChargeStatus / CancelCharge (ใช้โดย PaymentTimeoutChecker และ repay) ─────

// newCardIntent สร้าง PaymentIntent บัตรผ่าน gateway (สถานะเริ่มต้น requires_payment_method)
func newCardIntent(t *testing.T, gw gateway.PaymentGateway, orderID string) string {
	t.Helper()
	res, err := gw.Charge(context.Background(), &gateway.ChargeRequest{
		OrderID: orderID, CustomerID: 1, Amount: 150.00, Currency: "THB", Method: "CREDIT_CARD",
	})
	if err != nil {
		t.Fatalf("Charge() error = %v", err)
	}
	return res.ChargeID
}

// payWithVisa จำลองลูกค้ากดจ่ายด้วย client_secret ที่ถืออยู่ (เหมือน confirmCardPayment ฝั่ง frontend)
func payWithVisa(piID string) (*stripe.PaymentIntent, error) {
	return paymentintent.Confirm(piID, &stripe.PaymentIntentConfirmParams{
		PaymentMethod: stripe.String("pm_card_visa"),
		ReturnURL:     stripe.String("https://example.com/return"),
	})
}

func assertChargeStatus(t *testing.T, gw gateway.PaymentGateway, piID string, want gateway.ChargeStatus) {
	t.Helper()
	got, err := gw.GetChargeStatus(context.Background(), piID)
	if err != nil {
		t.Fatalf("GetChargeStatus(%s) error = %v", piID, err)
	}
	if got != want {
		t.Fatalf("GetChargeStatus(%s) = %s, want %s", piID, got, want)
	}
	t.Logf("%s → %s", piID, got)
}

// PaymentIntent ที่ยังไม่มีใครจ่าย = OPEN → timeout checker จะ cancel
func TestStripeGetChargeStatus_UnpaidIsOpen(t *testing.T) {
	gw := getTestGateway(t)
	pi := newCardIntent(t, gw, "order-test-status-open")
	assertChargeStatus(t, gw, pi, gateway.ChargeStatusOpen)
}

// ลูกค้าจ่ายสำเร็จ (webhook จะมาหรือไม่ก็ตาม) = SUCCEEDED → timeout checker ต้อง reconcile ไม่ใช่ cancel
func TestStripeGetChargeStatus_PaidIsSucceeded(t *testing.T) {
	initTestStripeKey(t)
	gw := getTestGateway(t)
	pi := newCardIntent(t, gw, "order-test-status-paid")
	if _, err := payWithVisa(pi); err != nil {
		t.Fatalf("confirm error = %v", err)
	}
	assertChargeStatus(t, gw, pi, gateway.ChargeStatusSucceeded)
}

// หัวใจของการแก้ race: หลัง CancelCharge ลูกค้าที่ถือ client_secret เดิมต้องจ่ายไม่ได้แล้ว
func TestStripeCancelCharge_OldClientSecretCannotPay(t *testing.T) {
	initTestStripeKey(t)
	gw := getTestGateway(t)
	pi := newCardIntent(t, gw, "order-test-cancel")

	if err := gw.CancelCharge(context.Background(), pi); err != nil {
		t.Fatalf("CancelCharge() error = %v", err)
	}
	assertChargeStatus(t, gw, pi, gateway.ChargeStatusCanceled)

	_, err := payWithVisa(pi)
	if err == nil {
		t.Fatal("confirm after cancel succeeded — customer could still pay a cancelled order")
	}
	if se, ok := err.(*stripe.Error); ok {
		t.Logf("confirm after cancel rejected: code=%s", se.Code)
	}
	assertChargeStatus(t, gw, pi, gateway.ChargeStatusCanceled)
}

// cancel ซ้ำ → Stripe ปฏิเสธ (checker ข้าม cancel เมื่อเห็น CANCELED อยู่แล้ว จึงไม่เจอกรณีนี้ตามปกติ)
func TestStripeCancelCharge_TwiceReturnsError(t *testing.T) {
	gw := getTestGateway(t)
	pi := newCardIntent(t, gw, "order-test-cancel-twice")
	if err := gw.CancelCharge(context.Background(), pi); err != nil {
		t.Fatalf("first CancelCharge() error = %v", err)
	}
	err := gw.CancelCharge(context.Background(), pi)
	if err == nil {
		t.Fatal("second CancelCharge() = nil, want error")
	}
	t.Logf("second cancel: %v", err)
}

// ลูกค้าจ่ายสำเร็จพอดีก่อน checker สั่ง cancel → Stripe ต้องปฏิเสธ cancel และเงินยังอยู่ (SUCCEEDED)
// checker อาศัยพฤติกรรมนี้: cancel ล้ม → ไม่ยกเลิก order → รอบหน้า reconcile
func TestStripeCancelCharge_PaidIntentIsRefused(t *testing.T) {
	initTestStripeKey(t)
	gw := getTestGateway(t)
	pi := newCardIntent(t, gw, "order-test-cancel-paid")
	if _, err := payWithVisa(pi); err != nil {
		t.Fatalf("confirm error = %v", err)
	}

	err := gw.CancelCharge(context.Background(), pi)
	if err == nil {
		t.Fatal("CancelCharge() on a paid intent = nil, want error")
	}
	t.Logf("cancel paid intent: %v", err)
	assertChargeStatus(t, gw, pi, gateway.ChargeStatusSucceeded)
}

// PromptPay ที่ออก QR แล้ว (requires_action) = OPEN และ cancel ได้ → QR เดิมใช้ไม่ได้
func TestStripeCancelCharge_PromptPayQR(t *testing.T) {
	gw := getTestGateway(t)
	res, err := gw.Charge(context.Background(), &gateway.ChargeRequest{
		OrderID: "order-test-cancel-promptpay", CustomerID: 1, Amount: 150.00, Currency: "THB", Method: "PROMPTPAY",
	})
	if err != nil {
		t.Fatalf("Charge() error = %v", err)
	}
	assertChargeStatus(t, gw, res.ChargeID, gateway.ChargeStatusOpen)
	if err := gw.CancelCharge(context.Background(), res.ChargeID); err != nil {
		t.Fatalf("CancelCharge() error = %v", err)
	}
	assertChargeStatus(t, gw, res.ChargeID, gateway.ChargeStatusCanceled)
}

// refund ซ้ำ (webhook retry หลัง refund สำเร็จแต่ DB ล้ม) ต้องได้ nil ไม่ใช่ error วนไม่จบ
func TestStripeRefund_AlreadyRefundedIsSuccess(t *testing.T) {
	initTestStripeKey(t)
	gw := getTestGateway(t)
	pi := newCardIntent(t, gw, "order-test-refund-twice")
	if _, err := payWithVisa(pi); err != nil {
		t.Fatalf("confirm error = %v", err)
	}
	if err := gw.Refund(context.Background(), pi, 0); err != nil {
		t.Fatalf("first Refund() error = %v", err)
	}
	if err := gw.Refund(context.Background(), pi, 0); err != nil {
		t.Fatalf("second Refund() error = %v, want nil (charge_already_refunded)", err)
	}
	t.Logf("%s refunded; second refund treated as success", pi)
}

// PaymentIntent ที่ไม่มีอยู่ → error (checker จะไม่แตะ order แล้วลองใหม่รอบหน้า)
func TestStripeGetChargeStatus_UnknownIntentReturnsError(t *testing.T) {
	gw := getTestGateway(t)
	_, err := gw.GetChargeStatus(context.Background(), "pi_does_not_exist_123")
	if err == nil {
		t.Fatal("GetChargeStatus(unknown) = nil error, want error")
	}
	t.Logf("unknown intent: %v", err)
}
