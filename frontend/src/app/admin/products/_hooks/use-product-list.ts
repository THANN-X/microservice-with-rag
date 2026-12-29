/**
 * use-product-list.ts — state ของตารางสินค้าในหน้า admin
 *
 * What: โหลดสินค้าตาม page/search/filter + โหลด master data (หมวดหมู่, attribute) ตอน mount
 * Why:  แยกออกจาก page.tsx เพื่อให้ตัวหน้าเหลือแต่ layout — ตรรกะ debounce / reset page /
 *       แปลง category tree เป็น list แบน อยู่รวมกันที่เดียว
 */
"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import { attributeService, categoryService, productService } from "@/lib/services";
import { APP_CONFIG } from "@/lib/constants";
import type { Attribute, Category, Product } from "@/lib/types";

export type StatusFilter = "" | "active" | "inactive";

/** เงื่อนไขที่ใช้ยิง API — รวมเป็นก้อนเดียวเพื่อให้ "เปลี่ยนตัวกรอง + กลับหน้า 1" เกิดพร้อมกัน = ยิงครั้งเดียว */
type ListQuery = {
  page: number;
  search: string;
  category: number | "";
  status: StatusFilter;
};

const INITIAL_QUERY: ListQuery = { page: 1, search: "", category: "", status: "" };

/** เลขหน้าที่จะโชว์เป็นปุ่ม — เลื่อนหน้าต่างตามหน้าปัจจุบัน สูงสุด MAX_BUTTONS ปุ่ม */
function paginationRange(page: number, totalPages: number, maxButtons = 5): number[] {
  let start = Math.max(1, page - 2);
  const end = Math.min(totalPages, start + maxButtons - 1);
  // ใกล้หน้าสุดท้ายแล้วหน้าต่างจะสั้นลง — ดึง start ถอยหลังให้ครบจำนวนปุ่ม
  if (end - start + 1 < maxButtons) start = Math.max(1, end - maxButtons + 1);
  return Array.from({ length: end - start + 1 }, (_, i) => start + i);
}

export function useProductList() {
  const [products, setProducts] = useState<Product[]>([]);
  const [categories, setCategories] = useState<Category[]>([]);
  const [attributes, setAttributes] = useState<Attribute[]>([]);
  const [loading, setLoading] = useState(true);
  const [total, setTotal] = useState(0);
  // search = ข้อความในช่องค้นหา (เปลี่ยนทุกตัวอักษร), query.search = คำที่ใช้ยิงจริง (หลัง debounce)
  const [search, setSearch] = useState("");
  const [query, setQuery] = useState<ListQuery>(INITIAL_QUERY);
  const [reloadCount, setReloadCount] = useState(0);
  const [fetchError, setFetchError] = useState(false);
  const limit = APP_CONFIG.PAGINATION.ADMIN_TABLE;

  // โหลด master data ครั้งเดียวตอน mount — เข้า/ออก route นี้ใหม่จะโหลดซ้ำ
  useEffect(() => {
    categoryService.list().then(setCategories).catch(() => {});
    attributeService.list().then(setAttributes).catch(() => {});
  }, []);

  useEffect(() => {
    // stale: query เปลี่ยนไปแล้วระหว่างรอ → ทิ้งคำตอบนี้ ไม่งั้นคำตอบเก่าที่มาช้าจะทับของใหม่
    let stale = false;
    const load = async () => {
      setLoading(true);
      setFetchError(false);
      try {
        const res = await productService.list({
          page: query.page,
          limit,
          search: query.search || undefined,
          category: query.category === "" ? undefined : query.category,
          // undefined = ดึงทั้งหมด, true/false = กรองตามสถานะ
          is_active: query.status === "" ? undefined : query.status === "active",
        });
        if (stale) return;
        setProducts(res.items ?? []);
        setTotal(res.total ?? 0);
      } catch {
        if (stale) return;
        setFetchError(true);
        setProducts([]);
        setTotal(0);
      }
      setLoading(false);
    };
    load();
    return () => {
      stale = true;
    };
  }, [query, reloadCount, limit]);

  // สั่งโหลดใหม่ผ่านตัวนับ ไม่ใช่เรียก fetch ตรงๆ — ลบ/บันทึกเสร็จช้าหลังผู้ใช้เปลี่ยนตัวกรองไปแล้ว
  // ก็ยังโหลดด้วยเงื่อนไขปัจจุบัน ไม่ใช่เงื่อนไขตอนที่กดปุ่ม
  const refetch = useCallback(() => setReloadCount((n) => n + 1), []);

  // เปลี่ยนเงื่อนไขค้นหา/กรอง → กลับหน้า 1 เสมอ
  // (ไม่งั้นค้างอยู่หน้า 5 ของผลลัพธ์เดิมที่อาจมีแค่ 1 หน้า → เจอตารางว่าง)
  const setPage = useCallback(
    (page: number) => setQuery((q) => (q.page === page ? q : { ...q, page })),
    []
  );
  const setCategoryFilter = useCallback(
    (category: number | "") => setQuery((q) => ({ ...q, category, page: 1 })),
    []
  );
  const setStatusFilter = useCallback(
    (status: StatusFilter) => setQuery((q) => ({ ...q, status, page: 1 })),
    []
  );

  // Debounce: หน่วง 300ms ก่อนยิง API — คำเดิมคืน q ตัวเดิม React จะไม่ render/ยิงซ้ำ
  useEffect(() => {
    const t = setTimeout(
      () => setQuery((q) => (q.search === search ? q : { ...q, search, page: 1 })),
      300
    );
    return () => clearTimeout(t);
  }, [search]);

  // WHAT: แปลง category tree เป็น list แบน ๆ เพื่อใช้ใน dropdown
  // WHY:  categories จาก API เป็น tree (มี children) — เดิม dropdown แสดงแค่ระดับบนสุด
  //       ทำให้เลือกหมวดหมู่ย่อยไม่ได้เลย
  const flatCategories = useMemo(() => {
    const out: { id: number; label: string }[] = [];
    const walk = (nodes: Category[], depth: number) => {
      nodes.forEach((c) => {
        out.push({ id: c.id, label: `${"  ".repeat(depth)}${depth > 0 ? "└ " : ""}${c.name}` });
        if (c.children?.length) walk(c.children, depth + 1);
      });
    };
    walk(categories, 0);
    return out;
  }, [categories]);

  const hasActiveFilter =
    query.search !== "" || query.category !== "" || query.status !== "";

  const clearFilters = useCallback(() => {
    setSearch("");
    setQuery(INITIAL_QUERY);
  }, []);

  const totalPages = Math.ceil(total / limit) || 1;

  return {
    // ข้อมูล
    products,
    attributes,
    flatCategories,
    loading,
    fetchError,
    refetch,
    // ตัวกรอง
    search, setSearch,
    categoryFilter: query.category, setCategoryFilter,
    statusFilter: query.status, setStatusFilter,
    hasActiveFilter,
    clearFilters,
    // การแบ่งหน้า
    page: query.page, setPage,
    total,
    limit,
    totalPages,
    pageButtons: paginationRange(query.page, totalPages),
  };
}
