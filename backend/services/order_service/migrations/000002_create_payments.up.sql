CREATE TABLE IF NOT EXISTS payments (
    id                VARCHAR(36)   PRIMARY KEY,
    order_id          VARCHAR(36)   NOT NULL REFERENCES orders(id),
    customer_id       BIGINT        NOT NULL,
    amount            DECIMAL(12,2) NOT NULL,
    currency          VARCHAR(3)    NOT NULL DEFAULT 'THB',
    status            VARCHAR(50)   NOT NULL DEFAULT 'PENDING',
    gateway           VARCHAR(50)   NOT NULL,
    gateway_charge_id VARCHAR(255),
    payment_method    VARCHAR(50),
    paid_at           TIMESTAMPTZ,
    failed_reason     TEXT,
    created_at        TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_payments_order_id          ON payments(order_id);
CREATE INDEX IF NOT EXISTS idx_payments_customer_id       ON payments(customer_id);
CREATE INDEX IF NOT EXISTS idx_payments_status            ON payments(status);
CREATE INDEX IF NOT EXISTS idx_payments_gateway_charge_id ON payments(gateway_charge_id);
