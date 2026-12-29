package http

// เทสต์ POST /orders ตั้งแต่ HTTP จนถึงคำตอบ โดยใช้ catalog client ตัวจริงคุยกับ catalog ปลอม
// WHY ไม่เทสต์แค่ service? — error ที่ถูกห่อด้วย %w นั้น httpcore.HandleError แกะไม่ออกแล้วตอบ 500
// → ต้องเช็ค status ที่ลูกค้าได้รับจริง

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"order_service/internal/adapter/client"
	"order_service/internal/core/domain"
	repo "order_service/internal/core/port/repo"
	"order_service/internal/core/service/command"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
)

type fakeOrderRepo struct {
	repo.OrderCommandRepository
	created int
}

func (f *fakeOrderRepo) RunInTx(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}
func (f *fakeOrderRepo) CreateOrder(context.Context, *domain.Order) error { f.created++; return nil }
func (f *fakeOrderRepo) SaveDomainEvents(context.Context, *domain.Order) error {
	return nil
}

func TestPlaceOrder_RefusesItemsThatAreNotForSale(t *testing.T) {
	// variant 1 ขายอยู่, 2 ถูกปิดขาย, 3 มาจาก catalog รุ่นเก่าที่ยังไม่ส่ง is_sellable
	bodies := map[string]string{
		"/catalog/variants/1": `{"variant_id":1,"product_name":"shirt","variant_name":"white","price":100,"is_sellable":true}`,
		"/catalog/variants/2": `{"variant_id":2,"product_name":"shirt","variant_name":"black","price":100,"is_sellable":false}`,
		"/catalog/variants/3": `{"variant_id":3,"product_name":"shirt","variant_name":"red","price":100}`,
	}
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, bodies[r.URL.Path])
	}))
	defer catalog.Close()

	cases := []struct {
		name, items string
		wantStatus  int
		wantBody    string
	}{
		{"for sale", `{"variant_id":1,"quantity":1}`, http.StatusCreated, "order placed"},
		{"turned off", `{"variant_id":2,"quantity":1}`, http.StatusGone, "shirt (black)"},
		// ชิ้นเดียวที่ปิดขายต้องทำให้ทั้ง order ไม่ถูกสร้าง ไม่ใช่ตัดชิ้นนั้นทิ้งเงียบๆ
		{"one of two turned off", `{"variant_id":1,"quantity":1},{"variant_id":2,"quantity":1}`, http.StatusGone, "shirt (black)"},
		{"catalog does not say", `{"variant_id":3,"quantity":1}`, http.StatusGone, "shirt (red)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orders := &fakeOrderRepo{}
			svc := command.NewOrderCommandService(orders, nil, nil, nil, client.NewCatalogClient(catalog.URL))
			h := NewOrderHandler(svc, nil)

			app := fiber.New()
			app.Post("/orders", func(c *fiber.Ctx) error { c.Locals("user_id", uint(1)); return c.Next() }, h.PlaceOrder)
			req := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(`{"items":[`+tc.items+`],"shipping_address":{
				"full_name":"a","phone":"1","address_line":"1","sub_district":"a","district":"a","province":"a","postal_code":"1"}}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != tc.wantStatus || !strings.Contains(string(body), tc.wantBody) {
				t.Errorf("got %d %s, want %d containing %q", resp.StatusCode, body, tc.wantStatus, tc.wantBody)
			}
			wantCreated := 0
			if tc.wantStatus == http.StatusCreated {
				wantCreated = 1
			}
			if orders.created != wantCreated {
				t.Errorf("orders created = %d, want %d", orders.created, wantCreated)
			}
		})
	}
}

// ตะกร้าจดราคาไว้ตอนหยิบใส่ → หน้า checkout โชว์ 1,000 แต่ catalog ขึ้นเป็น 1,200 ไปแล้ว
// ต้องไม่สร้าง order เงียบๆ ในราคาที่ลูกค้าไม่เคยเห็น
func TestPlaceOrder_ExpectedPrice(t *testing.T) {
	bodies := map[string]string{
		"/catalog/variants/1": `{"variant_id":1,"product_name":"shoes","variant_name":"white","price":1200,"is_sellable":true}`,
		"/catalog/variants/2": `{"variant_id":2,"product_name":"socks","variant_name":"black","price":19.99,"is_sellable":true}`,
		"/catalog/variants/3": `{"variant_id":3,"product_name":"hat","variant_name":"red","price":300,"is_sellable":false}`,
	}
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, bodies[r.URL.Path])
	}))
	defer catalog.Close()

	const (
		shoesChanged = `{"variant_id":1,"product_name":"shoes","variant_name":"white","expected_price":1000,"current_price":1200}`
		socksChanged = `{"variant_id":2,"product_name":"socks","variant_name":"black","expected_price":25,"current_price":19.99}`
	)
	cases := []struct {
		name, items string
		wantStatus  int
		wantTotal   float64 // เฉพาะเมื่อสร้าง order: ต้องเป็นราคา catalog เสมอ
		wantChanged string  // เฉพาะ 409: "items" ใน body
	}{
		{"not sent, like an older page", `{"variant_id":1,"quantity":2}`, 201, 2400, ""},
		{"null counts as not sent", `{"variant_id":1,"quantity":1,"expected_price":null}`, 201, 1200, ""},
		{"same price", `{"variant_id":1,"quantity":2,"expected_price":1200}`, 201, 2400, ""},
		{"same price with satang", `{"variant_id":2,"quantity":1,"expected_price":19.99}`, 201, 19.99, ""},
		// 0.1+0.2 แบบ float: ต่างกันแค่ที่ทศนิยมตำแหน่งไกลๆ ไม่ใช่ราคาเปลี่ยน
		{"float noise is not a change", `{"variant_id":2,"quantity":1,"expected_price":19.990000000000002}`, 201, 19.99, ""},
		{"price went up", `{"variant_id":1,"quantity":1,"expected_price":1000}`, 409, 0, `[` + shoesChanged + `]`},
		{"price went down", `{"variant_id":2,"quantity":1,"expected_price":25}`, 409, 0, `[` + socksChanged + `]`},
		{"one satang apart", `{"variant_id":2,"quantity":1,"expected_price":19.98}`, 409, 0,
			`[{"variant_id":2,"product_name":"socks","variant_name":"black","expected_price":19.98,"current_price":19.99}]`},
		// ปลอมราคาเป็น 0 หรือ 1 บาท ก็ไม่ได้ของถูกลง
		{"zero is a price, not a missing value", `{"variant_id":1,"quantity":1,"expected_price":0}`, 409, 0,
			`[{"variant_id":1,"product_name":"shoes","variant_name":"white","expected_price":0,"current_price":1200}]`},
		// บอกครบทุกชิ้นในครั้งเดียว ลูกค้าไม่ต้องกดสั่งซ้ำทีละชิ้น
		{"reports every changed item", `{"variant_id":1,"quantity":1,"expected_price":1000},{"variant_id":2,"quantity":1,"expected_price":25}`,
			409, 0, `[` + shoesChanged + `,` + socksChanged + `]`},
		{"only the changed item is reported", `{"variant_id":2,"quantity":1,"expected_price":19.99},{"variant_id":1,"quantity":1,"expected_price":1000}`,
			409, 0, `[` + shoesChanged + `]`},
		// ของที่ปิดขายต้องเอาออกจากตะกร้าก่อน ยืนยันราคาใหม่ไปก็สั่งไม่ได้อยู่ดี
		{"turned off wins over a changed price", `{"variant_id":1,"quantity":1,"expected_price":1000},{"variant_id":3,"quantity":1,"expected_price":300}`, 410, 0, ""},
		{"negative", `{"variant_id":1,"quantity":1,"expected_price":-1}`, 400, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orders := &fakeOrderRepo{}
			svc := command.NewOrderCommandService(orders, nil, nil, nil, client.NewCatalogClient(catalog.URL))
			h := NewOrderHandler(svc, nil)

			app := fiber.New()
			app.Post("/orders", func(c *fiber.Ctx) error { c.Locals("user_id", uint(1)); return c.Next() }, h.PlaceOrder)
			req := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(`{"items":[`+tc.items+`],"shipping_address":{
				"full_name":"a","phone":"1","address_line":"1","sub_district":"a","district":"a","province":"a","postal_code":"1"}}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("got %d %s, want %d", resp.StatusCode, raw, tc.wantStatus)
			}

			var body struct {
				Error string          `json:"error"`
				Code  string          `json:"code"`
				Items json.RawMessage `json:"items"`
				Order struct {
					TotalAmount float64 `json:"total_amount"`
				} `json:"order"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("body %s: %v", raw, err)
			}
			if body.Order.TotalAmount != tc.wantTotal {
				t.Errorf("order total %v, want the catalog price %v", body.Order.TotalAmount, tc.wantTotal)
			}
			if string(body.Items) != tc.wantChanged {
				t.Errorf("changed items %s, want %s", body.Items, tc.wantChanged)
			}
			if tc.wantStatus == 409 && (body.Code != "PRICE_CHANGED" || body.Error == "") {
				t.Errorf("code %q error %q, want PRICE_CHANGED and a message", body.Code, body.Error)
			}
			wantCreated := 0
			if tc.wantStatus == 201 {
				wantCreated = 1
			}
			if orders.created != wantCreated {
				t.Errorf("orders created = %d, want %d", orders.created, wantCreated)
			}
		})
	}
}
