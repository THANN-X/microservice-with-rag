// WHAT: เทสต์ validatePayment — ตัดสินว่า order-service ควร start หรือ panic ตาม config ของ payment
//
// WHY ต้องมีเทสต์ชุดนี้?
//
//	config ที่ผิดแบบนี้ไม่ทำให้อะไรพังตอน start — มันพังตอนลูกค้าจ่ายเงิน
//	(Stub เปิดให้ยิง webhook ปลอม หรือ webhook จริงโดนปฏิเสธจน order ถูกยกเลิก)
//	เทสต์ชุดนี้ล็อกไว้ว่าทุกกรณีที่ไม่ตั้งใจต้องถูกปฏิเสธตั้งแต่ start
package config

import "testing"

func TestValidatePayment(t *testing.T) {
	tests := []struct {
		name          string
		stripeKey     string
		webhookSecret string
		gateway       string
		wantErr       bool
	}{
		{name: "stripe test mode ครบ", stripeKey: "sk_test_x", webhookSecret: "whsec_x", wantErr: false},
		{name: "stripe live mode ครบ", stripeKey: "sk_live_x", webhookSecret: "whsec_x", wantErr: false},
		{name: "เปิด stub อย่างตั้งใจ", gateway: "stub", wantErr: false},

		// เดิมกรณีนี้สลับไปใช้ Stub เงียบๆ (fail-open)
		{name: "ไม่มีอะไรเลย", wantErr: true},
		// เดิมกรณีนี้ start ได้ แต่ webhook ถูกปฏิเสธทุกครั้ง → order ถูกยกเลิกใน 30 นาที
		{name: "มี key แต่ไม่มี webhook secret", stripeKey: "sk_test_x", wantErr: true},
		{name: "stub พร้อม key — กำกวม", stripeKey: "sk_test_x", webhookSecret: "whsec_x", gateway: "stub", wantErr: true},
		{name: "พิมพ์ชื่อ gateway ผิด", gateway: "stup", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePayment(tt.stripeKey, tt.webhookSecret, tt.gateway)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validatePayment() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestIsLiveStripeKey(t *testing.T) {
	cases := map[string]bool{
		"sk_live_abc": true,
		"rk_live_abc": true,
		"sk_test_abc": false,
		"":            false,
	}
	for key, want := range cases {
		if got := isLiveStripeKey(key); got != want {
			t.Errorf("isLiveStripeKey(%q) = %v, want %v", key, got, want)
		}
	}
}
