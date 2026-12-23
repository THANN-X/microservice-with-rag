// WHAT: Stub Payment Gateway สำหรับ development/testing
// TODO: แทนที่ด้วย Stripe (github.com/stripe/stripe-go)
//       หรือ Omise (github.com/omise/omise-go) สำหรับ production
package client

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	gateway "order_service/internal/core/port/gateway"
)

type StubPaymentGateway struct{}

func NewStubPaymentGateway() gateway.PaymentGateway {
	return &StubPaymentGateway{}
}

func (g *StubPaymentGateway) Name() string { return "STUB" }

// Charge จำลองการ charge เงิน — always returns SUCCESS
func (g *StubPaymentGateway) Charge(_ context.Context, _ *gateway.ChargeRequest) (*gateway.ChargeResponse, error) {
	return &gateway.ChargeResponse{
		ChargeID: "ch_stub_" + uuid.NewString()[:8],
		Status:   "SUCCESS",
	}, nil
}

// VerifyWebhook จำลองการ verify webhook — parse JSON body ตรงๆ
// TODO: production ต้อง verify signature ด้วย HMAC/RSA จาก gateway
func (g *StubPaymentGateway) VerifyWebhook(_ string, payload []byte) (*gateway.WebhookEvent, error) {
	var evt gateway.WebhookEvent
	if err := json.Unmarshal(payload, &evt); err != nil {
		return nil, err
	}
	return &evt, nil
}

// Refund จำลองการ refund — always succeeds
func (g *StubPaymentGateway) Refund(_ context.Context, _ string, _ float64) error {
	return nil
}

// GetChargeStatus ของ stub คืน OPEN เสมอ
// WHY ไม่คืน SUCCEEDED?
//   - stub ไม่มีเงินจริง ถ้าคืน SUCCEEDED → timeout checker จะ mark order PAID ทั้งที่ไม่มีใครจ่าย
//   - OPEN → checker ทำแบบเดิมก่อนมี gateway check คือ cancel order ที่ค้างจ่าย
func (g *StubPaymentGateway) GetChargeStatus(_ context.Context, _ string) (gateway.ChargeStatus, error) {
	return gateway.ChargeStatusOpen, nil
}

// CancelCharge ของ stub ไม่ต้องทำอะไร — ไม่มี charge จริงให้ยกเลิก
func (g *StubPaymentGateway) CancelCharge(_ context.Context, _ string) error {
	return nil
}
