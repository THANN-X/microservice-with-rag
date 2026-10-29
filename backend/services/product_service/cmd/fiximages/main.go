// Command fiximages ซ่อมรูป (และชื่อ/คำอธิบายเท่าที่จำเป็น) ของสินค้าที่ seed ลง DB ไปแล้ว
//
// WHY ไม่ re-seed ทับ?
//   - cmd/seed จะ TRUNCATE ทุกตารางแล้วสร้างใหม่ → product ID เปลี่ยนหมด
//     ของใน cart/order ที่อ้าง product ID เดิมจะเสีย และ catalog (MongoDB) จะเหลือ document เก่าค้าง
//   - ตัวนี้ update ทับทีละชิ้นผ่าน domain method → raise domain event ลง outbox
//     → Kafka → catalog_service อัปเดต read model ตามให้เอง ข้อมูลจึงตรงกันทั้งระบบ
//
// การใช้งาน (รันจากโฟลเดอร์ backend/services/product_service):
//
//	go run ./cmd/fiximages          # dry-run: แสดงว่าจะเปลี่ยนอะไรบ้าง ไม่แตะ DB
//	go run ./cmd/fiximages -apply   # เขียนจริง
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"

	repository "product_service/internal/adapter/repository/postgres"
	"product_service/internal/config"
	"product_service/internal/core/domain"
	"product_service/internal/seeddata"

	"gorm.io/gorm"
)

// adminUserID คือผู้แก้ไขที่จะถูกบันทึกลง updated_by และใน event
const adminUserID = 1

func main() {
	apply := flag.Bool("apply", false, "เขียนลงฐานข้อมูลจริง (ค่าเริ่มต้นคือ dry-run)")
	flag.Parse()

	cfg := config.Loadconfig()
	db := config.OpenDatabase(cfg.GetDSN())

	_, queryRepo := repository.NewProductRepository(db)
	ctx := context.Background()

	// ดึงสินค้าทั้งหมด (IsActive = nil → เอาทั้ง active และ inactive)
	products, total, err := queryRepo.FindAll(ctx, domain.ProductFilter{Page: 1, Limit: 1000})
	if err != nil {
		log.Fatalf("failed to list products: %v", err)
	}
	fmt.Printf("🔍 พบสินค้า %d ชิ้นในฐานข้อมูล\n", total)

	var updated, skipped, unmatched int

	for i := range products {
		p := &products[i]

		// ลองจับจากชื่อในแคตตาล็อกก่อน (กรณีสินค้าถูก fixup ไปแล้วหรือ seed ด้วยแคตตาล็อกใหม่)
		// ถ้าไม่เข้าค่อยใช้ LegacyRules ซึ่งรู้จักชื่อชุดเดิมที่ seed ไว้ก่อนหน้า
		item, matchedByName := seeddata.FindByProductName(p.Name)
		var rule seeddata.LegacyRule
		if !matchedByName {
			var ok bool
			rule, ok = matchRule(p.Name)
			if !ok {
				fmt.Printf("⚠️  #%d ไม่รู้จักชนิดสินค้า: %s (ข้าม)\n", p.ID, p.Name)
				unmatched++
				continue
			}

			item, ok = seeddata.ByKey(keyFor(rule, categorySlug(p)))
			if !ok {
				log.Fatalf("catalog item %q not found (แก้ LegacyRules ให้ตรงกับ Catalog)", rule.Key)
			}
		}

		newImages := item.ImageFor(p.ID)

		newName := p.Name
		if rule.Rename {
			// ชื่อเดิมไม่มีรูปที่ตรงจริงๆ → เปลี่ยนชื่อให้ตรงกับสินค้าที่รูปเป็นอยู่
			// แบรนด์เดิมถูกดึงกลับมาใช้ เพื่อให้ชื่อยังอยู่ในตระกูลเดิมของแคตตาล็อก
			newName = item.Name(brandOf(p.Name))
		}
		// คำอธิบายเดิมเป็นข้อความกลางๆ ระดับหมวด (สินค้าทุกชิ้นในหมวดใช้ประโยคเดียวกัน)
		// → เขียนทับด้วยคำอธิบายเฉพาะของสินค้าชิ้นนั้น
		newDesc := item.Description

		if sameImages(p.ImageURLs, newImages) && newName == p.Name && newDesc == p.Description && variantsHaveImages(p, newImages) {
			skipped++
			continue
		}

		fmt.Printf("✏️  #%d %s\n", p.ID, p.Name)
		if newName != p.Name {
			fmt.Printf("      ชื่อใหม่ : %s\n", newName)
		}
		fmt.Printf("      รูปใหม่  : %s\n", strings.Join(newImages, ", "))

		if !*apply {
			updated++
			continue
		}

		if err := applyFix(ctx, db, p.ID, newName, newDesc, newImages); err != nil {
			log.Fatalf("failed to update product %d: %v", p.ID, err)
		}
		updated++
	}

	mode := "DRY-RUN (ยังไม่เขียน DB)"
	if *apply {
		mode = "อัปเดตแล้ว"
	}
	fmt.Printf("\n✅ %s — เปลี่ยน %d ชิ้น, ไม่ต้องแก้ %d ชิ้น, จับคู่ไม่ได้ %d ชิ้น\n", mode, updated, skipped, unmatched)
	if !*apply && updated > 0 {
		fmt.Println("   รันซ้ำด้วย -apply เพื่อเขียนลงฐานข้อมูลจริง")
	}
}

// applyFix โหลด aggregate ใหม่ใน transaction แล้วแก้ผ่าน domain method
// ทุก method ที่เรียกจะ raise domain event → repo.UpdateProduct เขียนลง outbox ใน transaction เดียวกัน
func applyFix(ctx context.Context, db *gorm.DB, productID uint, name, desc string, images []string) error {
	return db.Transaction(func(tx *gorm.DB) error {
		cmdRepo, _ := repository.NewProductRepository(tx)

		product, err := cmdRepo.GetProductByID(ctx, productID)
		if err != nil {
			return err
		}

		if err := product.UpdateInfo(name, desc); err != nil {
			return err
		}

		product.UpdateProductImages(images, adminUserID)

		// variant ถือรูปของตัวเองแยกจาก product → ต้องอัปเดตด้วย ไม่งั้นหน้า variant ยังโชว์รูปเดิม
		for _, v := range product.Variants {
			if err := product.UpdateVariantImages(v.ID, images, adminUserID); err != nil {
				return err
			}
		}

		return cmdRepo.UpdateProduct(ctx, product)
	})
}

// matchRule หา rule แรกที่คีย์เวิร์ดปรากฏในชื่อสินค้า (LegacyRules เรียงจากเจาะจงสุดไว้แล้ว)
func matchRule(name string) (seeddata.LegacyRule, bool) {
	for _, r := range seeddata.LegacyRules {
		if strings.Contains(name, r.Keyword) {
			return r, true
		}
	}
	return seeddata.LegacyRule{}, false
}

// keyFor เลือก item key ตามหมวดจริงของสินค้า (เสื้อผ้าชิ้นเดียวกันถูก seed ลงได้ทั้งชายและหญิง)
func keyFor(rule seeddata.LegacyRule, slug string) string {
	if slug == "womenswear" && rule.WomenKey != "" {
		return rule.WomenKey
	}
	return rule.Key
}

func categorySlug(p *domain.Product) string {
	if len(p.Categories) == 0 {
		return ""
	}
	return p.Categories[0].Slug
}

// brandOf ดึงชื่อแบรนด์ออกจากชื่อสินค้าเดิม เพื่อคงแบรนด์ไว้ตอนเปลี่ยนชื่อสินค้า
func brandOf(name string) string {
	for _, b := range seeddata.Brands {
		if strings.Contains(name, b) {
			return b
		}
	}
	return seeddata.Brands[0]
}

func sameImages(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// variantsHaveImages ตรวจว่าทุก variant ถือรูปชุดเดียวกับ product แล้วหรือยัง
// (ใช้ตัดสินใจว่าจะข้ามสินค้าชิ้นนี้ได้ไหม — ป้องกันการ emit event ซ้ำเวลารันหลายรอบ)
func variantsHaveImages(p *domain.Product, images []string) bool {
	for _, v := range p.Variants {
		if !sameImages(v.ImageURLs, images) {
			return false
		}
	}
	return true
}
