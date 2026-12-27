package repository

// เทสต์กับ Postgres จริง: variant ที่เปิดขายของสินค้าเดียวกันห้ามมีตัวเลือกซ้ำกัน
// รันแบบเดียวกับ product_repo_update_test.go (ต้องตั้ง PRODUCT_SERVICE_TEST_DSN)

import (
	"context"
	"database"
	"errors"
	"errs"
	"fmt"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"product_service/internal/adapter/repository/postgres/entity"
	dto "product_service/internal/core/port/service/dto"
	"product_service/internal/core/service/command"
)

func TestVariantOptions_NoTwoActiveVariantsAlike(t *testing.T) {
	dsn := os.Getenv("PRODUCT_SERVICE_TEST_DSN")
	if dsn == "" {
		t.Skip("PRODUCT_SERVICE_TEST_DSN not set")
	}
	db, err := database.ConnectPostgres(dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := db.AutoMigrate(&entity.AttributeEntity{}, &entity.AttributeValueEntity{},
		&entity.CategoryEntity{}, &entity.ProductEntity{}, &entity.ProductVariantEntity{}, &entity.OutboxEventEntity{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cmdRepo, _ := NewProductRepository(db)
	svc := command.NewProductCommandService(cmdRepo, NewOutboxRepository(db), nil)
	ctx := context.Background()
	const admin = uint(99)

	isConflict := func(err error) bool {
		var app errs.AppError
		return errors.As(err, &app) && app.Code == http.StatusConflict
	}
	setActive := func(f *fixture, i int, active bool) error {
		return svc.SetVariantActive(ctx, admin, f.productID, f.variants[i], active)
	}
	hide := func(t *testing.T, f *fixture, variants ...int) {
		t.Helper()
		for _, i := range variants {
			if err := setActive(f, i, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	// addAlike เพิ่ม variant ที่ตัวเลือกเหมือน variant ของ fixture
	addAlike := func(f *fixture, sku string) error {
		var v entity.ProductVariantEntity
		if err := db.Preload("AttributeValues").First(&v, f.variants[0]).Error; err != nil {
			return err
		}
		return svc.AddVariant(ctx, admin, &dto.AddVariantReq{
			ProductID: f.productID, Sku: fmt.Sprintf("%s-%d", sku, time.Now().UnixNano()), Name: "new", Price: 1, Stock: 1,
			AttributeValueIDs: []uint{v.AttributeValues[0].ID}})
	}
	countActive := func(t *testing.T, f *fixture) int64 {
		t.Helper()
		var n int64
		if err := db.Model(&entity.ProductVariantEntity{}).Where("product_id = ? AND is_active", f.productID).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	// newOptionsFixture: variant สองตัวของ fixture มีตัวเลือกเหมือนกันและเปิดขายทั้งคู่ เหมือนข้อมูลเก่าที่ซ้ำอยู่ก่อนแล้ว
	newOptionsFixture := func(t *testing.T) *fixture {
		f := newFixture(t, db)
		t.Cleanup(func() { // ทำก่อน cleanup ของ fixture: ลบตัวที่เทสต์เพิ่ม
			extra := db.Unscoped().Model(&entity.ProductVariantEntity{}).Select("id").Where("product_id = ? AND id NOT IN ?", f.productID, f.variants[:])
			db.Exec("DELETE FROM variant_values WHERE variant_id IN (?)", extra)
			db.Exec("DELETE FROM product_variant_entities WHERE product_id = ? AND id NOT IN ?", f.productID, f.variants[:])
			db.Unscoped().Where("aggregate_id = ?", fmt.Sprint(f.productID)).Delete(&entity.OutboxEventEntity{})
		})
		return f
	}
	// together ยิงสองคำสั่งพร้อมกัน แล้วคืนจำนวนที่สำเร็จ (อีกตัวต้องได้ 409)
	together := func(t *testing.T, a, b func() error) int {
		t.Helper()
		var wg sync.WaitGroup
		results := make([]error, 2)
		for i, run := range []func() error{a, b} {
			wg.Add(1)
			go func() { defer wg.Done(); results[i] = run() }()
		}
		wg.Wait()
		ok := 0
		for _, err := range results {
			if err == nil {
				ok++
			} else if !isConflict(err) {
				t.Errorf("want a conflict, got %v", err)
			}
		}
		return ok
	}

	t.Run("add", func(t *testing.T) {
		f := newOptionsFixture(t)
		if err := addAlike(f, "dup"); !isConflict(err) {
			t.Errorf("add next to an active twin: got %v, want a conflict", err)
		}
		hide(t, f, 0, 1)
		if err := addAlike(f, "replacement"); err != nil {
			t.Errorf("replace hidden variants: %v", err)
		}
	})

	t.Run("activate", func(t *testing.T) {
		f := newOptionsFixture(t)
		if err := setActive(f, 0, true); err != nil {
			t.Errorf("already active: %v", err)
		}
		hide(t, f, 0)
		if err := setActive(f, 0, true); !isConflict(err) {
			t.Errorf("activate next to an active twin: got %v, want a conflict", err)
		}
		hide(t, f, 1)
		if err := setActive(f, 0, true); err != nil {
			t.Errorf("activate after hiding the twin: %v", err)
		}
	})

	// รันหลายรอบ เพราะถ้าไม่มี lock จะพลาดเฉพาะจังหวะที่ชนกันพอดี
	t.Run("at the same time", func(t *testing.T) {
		for range 20 {
			f := newOptionsFixture(t)
			hide(t, f, 0, 1)
			ok := together(t, func() error { return addAlike(f, "a") }, func() error { return addAlike(f, "b") })
			if n := countActive(t, f); ok != 1 || n != 1 {
				t.Fatalf("add twice: %d succeeded, %d active", ok, n)
			}

			f = newOptionsFixture(t)
			hide(t, f, 0, 1)
			ok = together(t, func() error { return setActive(f, 0, true) }, func() error { return setActive(f, 1, true) })
			if n := countActive(t, f); ok != 1 || n != 1 {
				t.Fatalf("activate both: %d succeeded, %d active", ok, n)
			}
		}
	})

	// หน้าแก้ไขสินค้าส่งราคากับสถานะของ variant เดียวกันพร้อมกัน — ต้องไม่ deadlock
	t.Run("price and status together", func(t *testing.T) {
		f := newOptionsFixture(t)
		hide(t, f, 1)
		for i := range 40 {
			ok := together(t,
				func() error { return setActive(f, 0, i%2 == 1) },
				func() error {
					return svc.UpdateVariantPrice(ctx, admin, &dto.UpdateVariantPriceReq{
						ProductID: f.productID, VariantID: f.variants[0], NewPrice: float64(i + 1)})
				})
			if ok != 2 {
				t.Fatalf("round %d: %d of 2 succeeded", i, ok)
			}
		}
	})
}
