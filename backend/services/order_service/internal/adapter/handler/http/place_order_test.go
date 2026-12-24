package http

// เทสต์ POST /orders ตั้งแต่ HTTP จนถึงคำตอบ โดยใช้ catalog client ตัวจริงคุยกับ catalog ปลอม
// WHY ไม่เทสต์แค่ service? — error ที่ถูกห่อด้วย %w นั้น httpcore.HandleError แกะไม่ออกแล้วตอบ 500
// → ต้องเช็ค status ที่ลูกค้าได้รับจริง

import (
	"context"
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
