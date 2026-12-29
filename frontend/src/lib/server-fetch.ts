/**
 * server-fetch.ts — Server-side fetch utilities สำหรับ public API
 *
 * Why: api.ts ใช้ browser-specific features (in-memory accessToken, credentials: "include")
 *      Server Components ไม่มี browser context → ใช้ api.ts ไม่ได้
 *      Next.js rewrites ใช้ได้เฉพาะ browser request เท่านั้น → SC ต้อง fetch ตรงไป BFF
 *      Products/Categories เป็น public routes (ไม่ต้องการ auth) → ไม่ต้องส่ง token
 *
 * CQRS: ฝั่งลูกค้าอ่านสินค้าจาก catalog_service (read model, MongoDB) ผ่าน /api/catalog/*
 *       ส่วน admin ยังใช้ product_service (write model, PostgreSQL) ผ่าน /api/products/*
 */

import type {
  Product,
  ProductListResponse,
  Category,
  Variant,
  ProductCategory,
  CatalogProduct,
  CatalogVariant,
  CatalogCategory,
  CatalogListResponse,
} from "./types";

// WHY || ไม่ใช่ ??: ค่าว่าง ("") ต้องนับว่าไม่ได้ตั้งด้วย (Docker ให้ค่าว่างเมื่อลืมประกาศ ARG)
// ถ้าปล่อยผ่าน fetch จะได้ที่อยู่ที่ไม่มีชื่อเครื่อง หน้าร้านค้างโดยไม่มี error
const BFF = process.env.BFF_URL || "http://localhost:8080";

/* ─── Catalog read model → shop shapes ───
 * catalog_service (MongoDB) ส่ง field คนละชื่อกับ product_service:
 *   product_id (ไม่ใช่ id), variant_id, attributes[{key,value}] (ไม่ใช่ options[{name,value}])
 * เรา map กลับเป็น Product/Variant ของ frontend เพื่อให้หน้า shop ใช้ type เดิมได้
 *
 * ตัว type ของ payload ดิบอยู่ใน types.ts (CatalogProduct / CatalogVariant / …)
 * ไม่ประกาศซ้ำที่นี่ จะได้มีที่เดียวที่ต้องแก้เวลา catalog_service เปลี่ยน schema
 */
function mapCatalogVariant(v: CatalogVariant): Variant {
  return {
    id: v.variant_id,
    sku: v.sku,
    name: v.name,
    price: v.price,
    stock: v.stock,
    is_active: v.is_active,
    image_urls: v.image_urls ?? [],
    options: (v.attributes ?? []).map((a) => ({ name: a.key, value: a.value })),
  };
}

function mapCatalogCategory(c: CatalogCategory): ProductCategory {
  return { id: c.category_id, name: c.name };
}

function mapCatalogProduct(c: CatalogProduct): Product {
  return {
    id: c.product_id,
    name: c.name,
    description: c.description,
    image_urls: c.image_urls ?? [],
    is_active: c.is_active,
    // ซ่อนตัวเลือกที่ admin ปิดขาย — เพื่อความสะดวกเท่านั้น ด่านจริงคือ order_service ที่ไม่รับ order
    variants: (c.variants ?? []).filter((v) => v.is_active).map(mapCatalogVariant),
    categories: (c.categories ?? []).map(mapCatalogCategory),
    created_by: 0,
  };
}

// ลูกค้าอ่านสินค้าจาก catalog_service (CQRS read model) — admin ใช้ product_service ตามเดิม
export async function serverFetchProducts(params: {
  page?: number;
  limit?: number;
  search?: string;
  category?: string;
  categoryIds?: number[];
}): Promise<ProductListResponse> {
  const q = new URLSearchParams();
  if (params.page)        q.set("page",         String(params.page));
  if (params.limit)       q.set("limit",        String(params.limit));
  if (params.search)      q.set("search",       params.search);
  if (params.category)    q.set("category_id",  params.category);
  if (params.categoryIds && params.categoryIds.length > 0) {
    q.set("category_ids", params.categoryIds.join(","));
  }

  try {
    const res = await fetch(`${BFF}/api/catalog/products?${q}`, {
      next: { revalidate: 60 },
    });
    if (!res.ok) return { items: [], total: 0, page: 1, page_size: 20, total_pages: 0 };
    const data: CatalogListResponse = await res.json();
    return {
      items: (data.items ?? []).map(mapCatalogProduct),
      total: data.total ?? 0,
      page: data.page ?? 1,
      page_size: data.page_size ?? 20,
      total_pages: data.total_pages ?? 0,
    };
  } catch {
    return { items: [], total: 0, page: 1, page_size: 20, total_pages: 0 };
  }
}

export async function serverFetchProduct(id: number): Promise<Product | null> {
  try {
    const res = await fetch(`${BFF}/api/catalog/products/${id}`, {
      next: { revalidate: 60 },
    });
    if (!res.ok) return null;
    const data: CatalogProduct = await res.json();
    // catalog กรองสินค้าที่ปิดขายออกแค่จากหน้ารายการ เปิดด้วยลิงก์ตรงยังได้ → ให้หน้านี้เป็น 404
    if (!data.is_active) return null;
    return mapCatalogProduct(data);
  } catch {
    return null;
  }
}

export async function serverFetchCategories(): Promise<Category[]> {
  try {
    const res = await fetch(`${BFF}/api/categories`, {
      next: { revalidate: 300 },
    });
    if (!res.ok) return [];
    // backend returns Category[] directly (not wrapped)
    const data = await res.json();
    return Array.isArray(data) ? data : [];
  } catch {
    return [];
  }
}
