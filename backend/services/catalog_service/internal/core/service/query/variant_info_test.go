package query

import (
	"catalog_service/internal/core/domain"
	repo "catalog_service/internal/core/port/repo"
	"context"
	"encoding/json"
	"testing"
)

type fakeReadRepo struct {
	repo.CatalogReadRepository
	product domain.CatalogProduct
}

func (f fakeReadRepo) FindByVariantID(context.Context, uint) (*domain.CatalogProduct, *domain.EmbeddedVariant, error) {
	return &f.product, &f.product.Variants[0], nil
}

// order_service ใช้ is_sellable ตัดสินว่ารับ order ไหม → ปิดชั้นไหนชั้นหนึ่งก็ต้องขายไม่ได้
// แต่ต้องยังได้ชื่อกับราคากลับไป เพราะ BFF ใช้คำตอบเดียวกันนี้แสดงของที่ค้างอยู่ในตะกร้า
func TestGetVariantInfo_IsSellable(t *testing.T) {
	cases := []struct {
		name                         string
		productActive, variantActive bool
		want                         bool
	}{
		{"both on", true, true, true},
		{"product off", false, true, false},
		{"only this variant off", true, false, false},
		{"both off", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewCatalogQueryService(fakeReadRepo{product: domain.CatalogProduct{
				Name: "shirt", IsActive: tc.productActive,
				Variants: []domain.EmbeddedVariant{{VariantID: 7, Name: "black", Price: 100, IsActive: tc.variantActive}},
			}})
			info, err := svc.GetVariantInfo(context.Background(), 7)
			if err != nil {
				t.Fatal(err)
			}

			// เช็คที่ JSON เพราะชื่อ field คือสัญญากับ order_service
			raw, err := json.Marshal(info)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got["is_sellable"] != tc.want {
				t.Errorf("is_sellable = %v, want %v", got["is_sellable"], tc.want)
			}
			if got["product_name"] != "shirt" || got["variant_name"] != "black" || got["price"] != 100.0 {
				t.Errorf("the cart can no longer show this item: %s", raw)
			}
		})
	}
}
