ALTER TABLE order_items
    DROP COLUMN IF EXISTS product_name,
    DROP COLUMN IF EXISTS variant_name,
    DROP COLUMN IF EXISTS image_url;
