-- WHAT: Rollback migration — ลบตารางทั้งหมดใน reverse dependency order
-- WHY ลำดับ DROP สำคัญ?
--   - order_items มี FK ไป orders → ต้อง drop order_items ก่อน
--   - outbox_event / inbox_event ไม่มี dependency → drop ลำดับใดก็ได้

DROP TABLE IF EXISTS order_items;
DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS outbox_event;
DROP TABLE IF EXISTS inbox_event;
