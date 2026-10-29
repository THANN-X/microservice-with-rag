-- WHAT: สร้างตารางทั้งหมดสำหรับ order_service ใน 1 migration
-- WHY ลำดับ CREATE สำคัญ?
--   orders → order_items (FK → orders.id)
--   outbox_event / inbox_event ไม่มี FK ออกนอก service (cross-service ref ทำผ่าน Kafka เท่านั้น)
--
-- WHY UUID (varchar(36)) สำหรับ PK ของ orders / order_items?
--   - UUID สร้างได้ฝั่ง aggregate ก่อน persist → aggregate-first design
--   - ไม่ต้องรอ DB sequence → domain events เก็บ ID ที่ถูกต้องได้ทันที
--
-- WHY decimal(12,2) สำหรับ total_amount?
--   - ป้องกัน floating point error ในการเงิน
--   - 12 digits total, 2 decimal → ไม่เกิน 9,999,999,999.99

-- ─── orders ───────────────────────────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS orders (
    id               VARCHAR(36)    PRIMARY KEY,
    customer_id      BIGINT         NOT NULL,
    status           VARCHAR(50)    NOT NULL DEFAULT 'PENDING',

    total_amount     DECIMAL(12,2)  NOT NULL DEFAULT 0,

    -- ShippingAddress (denormalized Value Object)
    ship_full_name    VARCHAR(255)  NOT NULL,
    ship_phone        VARCHAR(30)   NOT NULL,
    ship_address_line TEXT          NOT NULL,
    ship_sub_district VARCHAR(100)  NOT NULL,
    ship_district     VARCHAR(100)  NOT NULL,
    ship_province     VARCHAR(100)  NOT NULL,
    ship_postal_code  VARCHAR(20)   NOT NULL,

    note             TEXT,
    created_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW()
);

-- WHY index status + customer_id?
--   - ListMyOrders: filter by customer_id + status
--   - Admin ListAllOrders: filter by status
CREATE INDEX IF NOT EXISTS idx_orders_customer_id ON orders(customer_id);
CREATE INDEX IF NOT EXISTS idx_orders_status      ON orders(status);
CREATE INDEX IF NOT EXISTS idx_orders_created_at  ON orders(created_at DESC);

-- ─── order_items ──────────────────────────────────────────────────────────────
CREATE TABLE IF NOT EXISTS order_items (
    id         VARCHAR(36)   PRIMARY KEY,
    order_id   VARCHAR(36)   NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    variant_id BIGINT        NOT NULL,
    quantity   INT           NOT NULL,
    unit_price DECIMAL(10,2) NOT NULL,  -- Price snapshot ณ เวลา order
    created_at TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_order_items_order_id ON order_items(order_id);

-- ─── outbox_event ─────────────────────────────────────────────────────────────
-- WHY outbox_event ไม่มี FK ไป orders?
--   - AggregateID อาจมี prefix ("cancel-{id}") สำหรับ compensation events
--   - Outbox processor ทำงาน generic ไม่ต้องรู้ business logic
CREATE TABLE IF NOT EXISTS outbox_event (
    id             VARCHAR(36)   PRIMARY KEY,
    topic          VARCHAR(255)  NOT NULL,
    aggregate_id   VARCHAR(255)  NOT NULL,  -- Kafka message key (partition routing)
    aggregate_type VARCHAR(100)  NOT NULL,
    event_type     VARCHAR(255)  NOT NULL,
    payload        JSONB         NOT NULL,
    status         VARCHAR(50)   NOT NULL DEFAULT 'PENDING',
    error_message  TEXT,
    retry_count    INT           NOT NULL DEFAULT 0,
    sent_at        TIMESTAMPTZ,
    created_at     TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);

-- WHY index (status, created_at)?
--   - OutboxProcessor query: WHERE status='PENDING' ORDER BY created_at ASC LIMIT 20
--   - Composite index ช่วยให้ covered index scan
CREATE INDEX IF NOT EXISTS idx_outbox_status_created ON outbox_event(status, created_at);

-- ─── inbox_event ──────────────────────────────────────────────────────────────
-- WHY Composite PK (id, consumer_id)?
--   - รองรับ multiple consumers ที่ต่างกัน process message เดียวกัน
--   - ตอนนี้มี consumer_id เดียว ("order-service") แต่ future-proof
CREATE TABLE IF NOT EXISTS inbox_event (
    id           VARCHAR(255)  NOT NULL,
    consumer_id  VARCHAR(255)  NOT NULL,
    processed_at TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    PRIMARY KEY (id, consumer_id)
);
