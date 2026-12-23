package mongo

// เทสต์กับ MongoDB จริง: event ของราคา, stock และ is_active ต้องไม่ปัดกันเองทิ้ง
//
// รัน: ตั้ง CATALOG_SERVICE_TEST_MONGO_URI แล้ว go test ./...  (สร้างฐานข้อมูลชั่วคราวเองและลบทิ้งตอนจบ)
// ไม่ได้ตั้ง → skip (CI ไม่มี MongoDB)

import (
	"catalog_service/internal/core/domain"
	repo "catalog_service/internal/core/port/repo"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	testProductID = uint(1)
	testVariantID = uint(10)
)

// newTestCatalog สร้างสินค้า 1 ตัว มี variant 10 (ตัวที่ถูกแก้) และ 11 (ต้องไม่ถูกแตะ)
func newTestCatalog(t *testing.T) (repo.CatalogWriteRepository, *mongo.Collection, func(uint) domain.EmbeddedVariant) {
	t.Helper()
	uri := os.Getenv("CATALOG_SERVICE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("CATALOG_SERVICE_TEST_MONGO_URI not set")
	}
	ctx := context.Background()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri).SetServerSelectionTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	db := client.Database(fmt.Sprintf("catalog_test_%d", time.Now().UnixNano()))
	t.Cleanup(func() {
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})

	write, read := NewCatalogRepository(db)
	if err := write.Upsert(ctx, &domain.CatalogProduct{ProductID: testProductID, Name: "p", IsActive: true}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	for _, id := range []uint{testVariantID, testVariantID + 1} {
		if err := write.AddVariant(ctx, testProductID, domain.EmbeddedVariant{VariantID: id, Price: 100, Stock: 10, IsActive: true}); err != nil {
			t.Fatalf("add variant: %v", err)
		}
	}
	variant := func(id uint) domain.EmbeddedVariant {
		t.Helper()
		_, v, err := read.FindByVariantID(ctx, id)
		if err != nil {
			t.Fatalf("find variant %d: %v", id, err)
		}
		return *v
	}
	return write, db.Collection(catalogCollection), variant
}

// ราคาเกิดก่อน (t) แต่มาถึงหลัง event stock (t+5ms) — เคยถูกปัดทิ้ง ร้านเลยขายราคาเก่าต่อไป
func TestVariantUpdates_DifferentFieldsDoNotBlockEachOther(t *testing.T) {
	base := time.Now()
	updates := map[string]func(repo.CatalogWriteRepository, time.Time) error{
		"price": func(r repo.CatalogWriteRepository, at time.Time) error {
			return r.UpdateVariantPrice(context.Background(), testProductID, testVariantID, 150, at)
		},
		"stock": func(r repo.CatalogWriteRepository, at time.Time) error {
			return r.UpdateVariantStock(context.Background(), testProductID, testVariantID, 7, at)
		},
		"active": func(r repo.CatalogWriteRepository, at time.Time) error {
			return r.SetVariantActive(context.Background(), testProductID, testVariantID, false, at)
		},
	}
	// ให้แต่ละเรื่องเป็น event ที่เก่าที่สุดและมาถึงทีหลังสุด
	for late := range updates {
		t.Run(late+" arrives last", func(t *testing.T) {
			write, _, variant := newTestCatalog(t)
			for name, update := range updates {
				if name == late {
					continue
				}
				if err := update(write, base.Add(5*time.Millisecond)); err != nil {
					t.Fatal(err)
				}
			}
			if err := updates[late](write, base); err != nil {
				t.Fatal(err)
			}

			if v := variant(testVariantID); v.Price != 150 || v.Stock != 7 || v.IsActive {
				t.Errorf("price=%v stock=%d active=%v, want 150 / 7 / false", v.Price, v.Stock, v.IsActive)
			}
			if v := variant(testVariantID + 1); v.Price != 100 || v.Stock != 10 || !v.IsActive {
				t.Errorf("the other variant changed: %+v", v)
			}
		})
	}
}

// guard เดิมต้องยังอยู่: event เก่าของเรื่องเดียวกันห้ามทับค่าที่ใหม่กว่า
func TestVariantUpdates_StaleEventOfSameFieldIsIgnored(t *testing.T) {
	write, _, variant := newTestCatalog(t)
	ctx, now := context.Background(), time.Now()
	old := now.Add(-time.Second)

	for _, err := range []error{
		write.UpdateVariantPrice(ctx, testProductID, testVariantID, 150, now),
		write.UpdateVariantPrice(ctx, testProductID, testVariantID, 120, old),
		write.UpdateVariantStock(ctx, testProductID, testVariantID, 7, now),
		write.UpdateVariantStock(ctx, testProductID, testVariantID, 9, old),
		write.SetVariantActive(ctx, testProductID, testVariantID, false, now),
		write.SetVariantActive(ctx, testProductID, testVariantID, true, old),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if v := variant(testVariantID); v.Price != 150 || v.Stock != 7 || v.IsActive {
		t.Errorf("price=%v stock=%d active=%v, want 150 / 7 / false", v.Price, v.Stock, v.IsActive)
	}
}

// ข้อมูลที่มีอยู่ก่อนแยกช่องเวลามีแค่ variants.updated_at → ต้องยังอัปเดตได้โดยไม่ต้อง migrate
func TestVariantUpdates_WorkOnDocumentsWithOnlyTheOldTimestamp(t *testing.T) {
	write, col, variant := newTestCatalog(t)
	ctx, now := context.Background(), time.Now()
	if _, err := col.UpdateOne(ctx, bson.M{"product_id": testProductID},
		bson.M{"$set": bson.M{"variants.0.updated_at": now}}); err != nil {
		t.Fatal(err)
	}
	if err := write.UpdateVariantPrice(ctx, testProductID, testVariantID, 150, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if v := variant(testVariantID); v.Price != 150 {
		t.Errorf("price = %v, want 150", v.Price)
	}
}
