package repository

// เทสต์กับ Postgres จริง: แก้สินค้าต้องเขียนเฉพาะช่องที่ตั้งใจแก้
// ค่าอื่นที่โหลดติดมาด้วยอาจเก่าไปแล้ว เพราะมีคนแก้ระหว่างที่โหลดกับบันทึก
//
// รัน: ตั้ง PRODUCT_SERVICE_TEST_DSN ให้ชี้ product_db แล้ว go test ./...
// ไม่ได้ตั้ง → skip (CI ไม่มี Postgres)

import (
	"context"
	"database"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"product_service/internal/adapter/repository/postgres/entity"
	"product_service/internal/core/domain"
	port "product_service/internal/core/port/repo"
	dto "product_service/internal/core/port/service/dto"
	"product_service/internal/core/service/command"

	"github.com/lib/pq"
	"gorm.io/gorm"
)

// interleavedRepo แทรก afterLoad (คำขออื่นที่ commit ไปแล้ว) ระหว่างที่ service โหลดสินค้ากับบันทึก
// และจดชื่อ event ไว้แทนการเขียน outbox
type interleavedRepo struct {
	port.ProductCommandRepository
	afterLoad func()
	events    []string
}

func (r *interleavedRepo) GetProductByID(ctx context.Context, id uint) (*domain.Product, error) {
	p, err := r.ProductCommandRepository.GetProductByID(ctx, id)
	if hook := r.afterLoad; hook != nil {
		r.afterLoad = nil
		hook()
	}
	return p, err
}

func (r *interleavedRepo) SaveDomainEvents(_ context.Context, p *domain.Product) error {
	for _, e := range p.PopDomainEvents() {
		r.events = append(r.events, e.EventName())
	}
	return nil
}

// productState คือทุกช่องที่คนแก้ได้ + ช่องที่ห้ามเปลี่ยน อ่านตรงจากฐานข้อมูล
type productState struct {
	Name, Description string
	Images            []string
	Active            bool
	Categories        []uint
	Variants          [2]variantState
}

type variantState struct {
	Price      float64
	Stock      int
	Images     []string
	Active     bool
	CreatedAt  time.Time
	Attributes int
}

type fixture struct {
	db                   *gorm.DB
	productID            uint
	variants, categories [2]uint
}

func (f *fixture) state(t *testing.T) productState {
	t.Helper()
	var p entity.ProductEntity
	if err := f.db.Preload("Categories").First(&p, f.productID).Error; err != nil {
		t.Fatal(err)
	}
	s := productState{Name: p.Name, Description: p.Description, Images: p.ImageURLs, Active: p.IsActive}
	for _, c := range p.Categories {
		s.Categories = append(s.Categories, c.ID)
	}
	for i, id := range f.variants {
		var v entity.ProductVariantEntity
		if err := f.db.Preload("AttributeValues").First(&v, id).Error; err != nil {
			t.Fatal(err)
		}
		s.Variants[i] = variantState{v.Price, v.Stock, v.ImageURLs, v.IsActive, v.CreatedAt, len(v.AttributeValues)}
	}
	return s
}

func newFixture(t *testing.T, db *gorm.DB) *fixture {
	t.Helper()
	suffix := time.Now().UnixNano()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	f := &fixture{db: db}
	attr := entity.AttributeEntity{Name: fmt.Sprintf("test-attr-%d", suffix)}
	must(db.Create(&attr).Error)
	value := entity.AttributeValueEntity{AttributeID: attr.ID, Value: "red"}
	must(db.Create(&value).Error)
	var cats [2]entity.CategoryEntity
	for i := range cats {
		cats[i] = entity.CategoryEntity{Name: "test", Slug: fmt.Sprintf("test-cat-%d-%d", suffix, i), IsActive: true}
		must(db.Create(&cats[i]).Error)
		f.categories[i] = cats[i].ID
	}
	row := entity.ProductEntity{
		Name: "old name", Description: "old", ImageURLs: pq.StringArray{"old.png"}, IsActive: true, CreatedBy: 1, UpdatedBy: 1,
		Categories: []entity.CategoryEntity{cats[0]},
	}
	for i := range f.variants {
		row.Variants = append(row.Variants, entity.ProductVariantEntity{
			Sku: fmt.Sprintf("test-sku-%d-%d", suffix, i), NameVariant: "v", Price: 100, Stock: 10, IsActive: true,
			ImageURLs: pq.StringArray{"old.png"}, AttributeValues: []entity.AttributeValueEntity{value},
		})
	}
	must(db.Create(&row).Error)
	f.productID = row.ID
	for i := range f.variants {
		f.variants[i] = row.Variants[i].ID
	}

	t.Cleanup(func() {
		db.Exec("DELETE FROM variant_values WHERE variant_id IN ?", f.variants[:])
		db.Exec("DELETE FROM product_categories WHERE product_id = ?", f.productID)
		db.Unscoped().Delete(&entity.ProductVariantEntity{}, f.variants[:])
		db.Unscoped().Delete(&entity.ProductEntity{}, f.productID)
		db.Unscoped().Delete(&entity.CategoryEntity{}, f.categories[:])
		db.Unscoped().Delete(&entity.AttributeValueEntity{}, value.ID)
		db.Unscoped().Delete(&entity.AttributeEntity{}, attr.ID)
	})
	return f
}

func TestProductEdits_DoNotOverwriteConcurrentChange(t *testing.T) {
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
	ctx := context.Background()

	// change: การแก้หนึ่งอย่าง กับผลที่ควรเห็นในฐานข้อมูล
	type change struct {
		apply  func(f *fixture, r *interleavedRepo) error
		expect func(f *fixture, s *productState)
		events []string
	}
	const admin = uint(99) // ต่างจากคนสร้าง (1) จะได้เช็ค updated_by ได้
	edits := map[string]change{
		"info": {
			func(f *fixture, r *interleavedRepo) error {
				return command.NewProductCommandService(r, nil, nil).UpdateProductGeneralInfo(ctx, admin, &dto.UpdateProductGeneralInfoReq{
					ProductID: f.productID, Name: "new name", Description: "new", CategoryIDs: []uint{f.categories[1]}})
			},
			func(f *fixture, s *productState) {
				s.Name, s.Description, s.Categories = "new name", "new", []uint{f.categories[1]}
			},
			[]string{"PRODUCT_INFO_UPDATED", "PRODUCT_CATEGORIES_UPDATED"},
		},
		"price": {
			func(f *fixture, r *interleavedRepo) error {
				return command.NewProductCommandService(r, nil, nil).UpdateVariantPrice(ctx, admin, &dto.UpdateVariantPriceReq{
					ProductID: f.productID, VariantID: f.variants[0], NewPrice: 150})
			},
			func(_ *fixture, s *productState) { s.Variants[0].Price = 150 },
			[]string{"PRODUCT_PRICE_CHANGED"},
		},
		"product images": {
			func(f *fixture, r *interleavedRepo) error {
				return command.NewProductCommandService(r, nil, nil).UpdateProductImages(ctx, admin, &dto.UpdateProductImagesReq{
					ProductID: f.productID, ImageURLs: []string{"new.png"}})
			},
			func(_ *fixture, s *productState) { s.Images = []string{"new.png"} },
			[]string{"PRODUCT_IMAGES_UPDATED"},
		},
		"variant images": {
			func(f *fixture, r *interleavedRepo) error {
				return command.NewProductCommandService(r, nil, nil).UpdateVariantImages(ctx, admin, &dto.UpdateVariantImagesReq{
					ProductID: f.productID, VariantID: f.variants[0], ImageURLs: []string{"new.png"}})
			},
			func(_ *fixture, s *productState) { s.Variants[0].Images = []string{"new.png"} },
			[]string{"PRODUCT_VARIANT_IMAGES_UPDATED"},
		},
	}
	concurrent := map[string]change{
		"sale": {
			apply:  func(f *fixture, r *interleavedRepo) error { return r.DecreaseStock(ctx, f.variants[0], 3) },
			expect: func(_ *fixture, s *productState) { s.Variants[0].Stock = 7 },
		},
		"hide product": {
			apply:  func(f *fixture, r *interleavedRepo) error { return r.SetProductActive(ctx, f.productID, false) },
			expect: func(_ *fixture, s *productState) { s.Active = false },
		},
		"hide variant": {
			apply:  func(f *fixture, r *interleavedRepo) error { return r.SetVariantActive(ctx, f.variants[0], false) },
			expect: func(_ *fixture, s *productState) { s.Variants[0].Active = false },
		},
		"other variant price": {
			apply: func(f *fixture, r *interleavedRepo) error {
				return command.NewProductCommandService(r, nil, nil).UpdateVariantPrice(ctx, admin, &dto.UpdateVariantPriceReq{
					ProductID: f.productID, VariantID: f.variants[1], NewPrice: 175})
			},
			expect: func(_ *fixture, s *productState) { s.Variants[1].Price = 175 },
		},
	}
	for name, e := range edits {
		concurrent[name] = e
	}

	for editName, edit := range edits {
		for otherName, other := range concurrent {
			if editName == otherName {
				continue
			}
			t.Run(editName+" while "+otherName, func(t *testing.T) {
				f := newFixture(t, db)
				want := f.state(t)
				other.expect(f, &want)
				edit.expect(f, &want)

				newRepo := func() *interleavedRepo {
					cmdRepo, _ := NewProductRepository(db)
					return &interleavedRepo{ProductCommandRepository: cmdRepo}
				}
				r := newRepo()
				var otherErr error
				r.afterLoad = func() { otherErr = other.apply(f, newRepo()) }
				if err := edit.apply(f, r); err != nil {
					t.Fatalf("%s: %v", editName, err)
				}
				if otherErr != nil {
					t.Fatalf("%s: %v", otherName, otherErr)
				}

				if got := f.state(t); !reflect.DeepEqual(got, want) {
					t.Errorf("state after both edits\n got %+v\nwant %+v", got, want)
				}
				var p entity.ProductEntity
				if err := db.First(&p, f.productID).Error; err != nil {
					t.Fatal(err)
				}
				if p.UpdatedBy != admin || !p.UpdatedAt.After(p.CreatedAt) {
					t.Errorf("updated_by = %d, updated_at = %s; the editor was not recorded", p.UpdatedBy, p.UpdatedAt)
				}
				if !slices.Equal(r.events, edit.events) {
					t.Errorf("events %v, want %v", r.events, edit.events)
				}
			})
		}
	}
}
