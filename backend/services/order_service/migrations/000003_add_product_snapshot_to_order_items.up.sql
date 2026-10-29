-- WHAT: เพิ่ม product snapshot fields ใน order_items
-- WHY Denormalization?
--   - Order คือ "สัญญา" ณ เวลานั้น — ชื่อสินค้า/รูปไม่ควรเปลี่ยน ถึงแม้ product ถูกแก้ทีหลัง
--   - ไม่ต้อง JOIN กับ catalog_service ตอน query orders → เร็วกว่า, ไม่มี cross-service dependency ตอน read
--   - ถ้า product ถูกลบ order ยังแสดงชื่อสินค้าถูกต้อง (data preservation)
--
-- WHY ไม่ทำตอนแรก?
--   - ตอน PlaceOrder ยังไม่มี server-side price lookup → ข้อมูลมาจาก client → ไม่ปลอดภัย
--   - หลังแก้บั๊ก price tampering (migration นี้) order_service จะ fetch จาก catalog_service เอง

ALTER TABLE order_items
    ADD COLUMN IF NOT EXISTS product_name  VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS variant_name  VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS image_url     TEXT         NOT NULL DEFAULT '';
