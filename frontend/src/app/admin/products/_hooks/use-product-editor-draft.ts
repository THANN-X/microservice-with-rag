/**
 * use-product-editor-draft.ts — สมองของ modal แก้ไขสินค้า (ไม่มี JSX เลย)
 *
 * What: เก็บค่าที่ผู้ใช้แก้เป็น draft → เทียบกับ baseline (ค่าที่อยู่ใน DB) ว่าอะไรเปลี่ยน →
 *       แปลงส่วนที่เปลี่ยนเป็น "op" (1 op = 1 API call) แล้วยิงพร้อมกันทีเดียว
 * Why:  ตรรกะส่วนนี้คือหัวใจของหน้าแก้ไขสินค้า (โดยเฉพาะการกันยิง adjustStock ซ้ำ
 *       ซึ่งถ้าพลาดจะสร้างประวัติปรับสต็อกซ้ำในระบบ) — แยกออกจาก JSX เพื่อให้
 *       อ่านและเทสได้โดยไม่ต้อง render
 * How:  ปุ่มบันทึกปุ่มเดียวเรียก save() → คืน SaveResult ให้ฝั่ง UI เอาไปแสดงข้อความ
 */
"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import { adminProductService } from "@/lib/services";
import { toUserMessage } from "@/lib/errors";
import type {
  Product,
  Variant,
  VariantOption,
  AdjustStockRequest,
  SetProductActiveRequest,
  SetVariantActiveRequest,
  UpdateProductGeneralInfoRequest,
  UpdateVariantPriceRequest,
} from "@/lib/types";

export type EditorTab = "general" | "images" | "variants";

export type VariantDraft = {
  price: string;
  newStock: string;
  stockReason: string;
  is_active: boolean;
  images: string[];
};

/**
 * op หนึ่งชิ้น = API call หนึ่งครั้ง
 * label ใช้บอกผู้ใช้ว่าอันไหนพัง, commit เลื่อน baseline ตามค่าที่ส่ง (เรียกเฉพาะ op ที่สำเร็จ)
 * first = ต้องเสร็จก่อนค่อยส่งตัวอื่น
 */
type SaveOp = { label: string; run: () => Promise<unknown>; commit: () => void; first?: boolean };

/** ค่าล่าสุดที่รู้ว่าอยู่ใน DB — ใช้เทียบว่าฟอร์มมีอะไรที่ยังไม่ได้บันทึก */
type Baseline = {
  name: string;
  description: string;
  categoryId: number | "";
  isActive: boolean;
  images: string[];
  variants: Variant[];
};

const toBaseline = (p: Product): Baseline => ({
  name: p.name,
  description: p.description ?? "",
  categoryId: p.categories?.[0]?.id ?? "",
  isActive: p.is_active ?? true,
  images: p.image_urls ?? [],
  variants: p.variants ?? [],
});

export type VariantDiff = {
  v: Variant;
  draft?: VariantDraft;
  price: boolean;
  stock: boolean;
  active: boolean;
  images: boolean;
  /** แก้สต็อกแล้วแต่ยังไม่กรอกเหตุผล — backend บังคับ */
  needsReason: boolean;
  /** ช่องราคาว่าง / ไม่ใช่ตัวเลข / ไม่เกิน 0 */
  priceInvalid: boolean;
  /** ช่องสต็อกว่าง / ไม่ใช่ตัวเลข / ไม่เกิน 0 */
  stockInvalid: boolean;
  /** กำลังเปิดขายตัวนี้ แต่มีตัวอื่นที่เปิดขายและตัวเลือกเหมือนกัน — backend ไม่รับ */
  twin?: Variant;
};

export type SaveResult =
  | { status: "blocked"; tab: EditorTab; text: string }
  | { status: "noop" }
  | { status: "ok"; count: number }
  /** savedCount > 0 = พังแค่บางส่วน ที่เหลือลง DB ไปแล้ว */
  | { status: "error"; text: string; savedCount: number };

const sameUrls = (a: string[], b: string[]) =>
  a.length === b.length && a.every((u, i) => u === b[i]);

/** ตัวเลือกชุดเดียวกันไหม ไม่สนลำดับ: [แดง, M] = [M, แดง] */
export function sameOptions(a: VariantOption[] = [], b: VariantOption[] = []) {
  const has = (list: VariantOption[], o: VariantOption) =>
    list.some((x) => x.name === o.name && x.value === o.value);
  return a.every((o) => has(b, o)) && b.every((o) => has(a, o));
}

export function useProductEditorDraft(product: Product | null) {
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [categoryId, setCategoryId] = useState<number | "">("");
  const [isActive, setIsActive] = useState(true);
  const [productImages, setProductImages] = useState<string[]>([]);
  const [drafts, setDrafts] = useState<Record<number, VariantDraft>>({});
  // save พังบางส่วน → เลื่อน baseline เฉพาะ op ที่สำเร็จ แล้วให้ diff ตัดสินเองว่ารอบหน้าต้องส่งอะไร
  //   ค่าเท่าเดิม → ไม่มี diff → ไม่ยิงซ้ำ (สำคัญกับ adjustStock เพราะยิงซ้ำ = ประวัติปรับสต็อกซ้ำ)
  //   แก้ช่องเดิมอีกครั้ง → มี diff → ส่งค่าใหม่
  // WHY ไม่จำแค่ชื่อ op ที่สำเร็จ: 300 → 350 (ผ่าน) → 360 จะถูกมองว่า "ราคาส่งไปแล้ว" ค่า 360 หายเงียบ
  const [baseline, setBaseline] = useState<Baseline | null>(null);
  const [saving, setSaving] = useState(false);

  const variants = useMemo(() => baseline?.variants ?? [], [baseline]);

  /* ── โหลดค่าเริ่มต้นจาก product ทุกครั้งที่เปลี่ยนตัวที่แก้ ── */
  useEffect(() => {
    if (!product) return;
    const base = toBaseline(product);
    setBaseline(base);
    setName(base.name);
    setDescription(base.description);
    setCategoryId(base.categoryId);
    setIsActive(base.isActive);
    setProductImages(base.images);
    const init: Record<number, VariantDraft> = {};
    base.variants.forEach((v) => {
      init[v.id] = {
        price: String(v.price),
        newStock: String(v.stock),
        stockReason: "",
        is_active: v.is_active ?? true,
        images: v.image_urls ?? [],
      };
    });
    setDrafts(init);
  }, [product]);

  const setDraft = useCallback(
    (id: number, patch: Partial<VariantDraft>) =>
      setDrafts((prev) => ({ ...prev, [id]: { ...prev[id], ...patch } })),
    []
  );

  /** แยกจาก setDraft เพราะรูปมาจาก upload ที่เสร็จทีหลัง — ต้องคำนวณจากรายการล่าสุด ไม่ใช่ตอนเริ่มอัป */
  const updateVariantImages = useCallback(
    (id: number, update: (prev: string[]) => string[]) =>
      setDrafts((prev) => ({ ...prev, [id]: { ...prev[id], images: update(prev[id].images) } })),
    []
  );

  const commitBase = (patch: Partial<Baseline>) =>
    setBaseline((prev) => prev && { ...prev, ...patch });
  const commitVariant = (id: number, patch: Partial<Variant>) =>
    setBaseline(
      (prev) =>
        prev && {
          ...prev,
          variants: prev.variants.map((v) => (v.id === id ? { ...v, ...patch } : v)),
        }
    );

  /* ── diff: อะไรเปลี่ยนไปบ้าง ── */
  const generalChanged = baseline ? name !== baseline.name || description !== baseline.description || categoryId !== baseline.categoryId : false;
  const activeChanged = baseline ? isActive !== baseline.isActive : false;
  const productImagesChanged = baseline ? !sameUrls(productImages, baseline.images) : false;

  const variantDiff: VariantDiff[] = useMemo(
    () =>
      variants.map((v) => {
        const d = drafts[v.id];
        if (!d) {
          return {
            v,
            price: false, stock: false, active: false, images: false,
            needsReason: false, priceInvalid: false, stockInvalid: false,
          };
        }
        // ช่องว่างจะ parse ได้ NaN — ต้องนับว่า "เปลี่ยนแล้ว" (ผู้ใช้ลบค่าทิ้งจริง)
        // แต่ห้ามปล่อยให้ยิง API ไม่งั้น new_stock/new_price จะกลายเป็น null ใน JSON
        const priceNum = parseFloat(d.price);
        const stockNum = parseInt(d.newStock);
        const price = priceNum !== v.price;
        const stock = stockNum !== v.stock;
        const active = (v.is_active ?? true) !== d.is_active;
        return {
          v,
          draft: d,
          price,
          stock,
          active,
          twin:
            active && d.is_active
              ? variants.find(
                  (o) => o.id !== v.id && drafts[o.id]?.is_active && sameOptions(o.options, v.options)
                )
              : undefined,
          images: !sameUrls(d.images, v.image_urls ?? []),
          needsReason: stock && !d.stockReason.trim(),
          // เขียนเป็น !(x > 0) ไม่ใช่ x <= 0 เพราะ NaN <= 0 เป็น false — ค่าว่างจะรอดด่านไปได้
          priceInvalid: price && !(priceNum > 0),
          stockInvalid: stock && !(stockNum > 0),
        };
      }),
    [variants, drafts]
  );

  /* ── ตัวเลข badge บนแท็บ ── */
  const generalCount = (generalChanged ? 1 : 0) + (activeChanged ? 1 : 0);
  const imagesCount =
    (productImagesChanged ? 1 : 0) + variantDiff.filter((d) => d.images).length;
  const variantsCount = variantDiff.filter((d) => d.price || d.stock || d.active).length;
  const totalChanges = generalCount + imagesCount + variantsCount;

  /* ── validation ที่ backend บังคับ (ดู UpdateProductGeneralInfoReq / AdjustStockReq) ── */
  const blockers: { tab: EditorTab; text: string }[] = [];
  // เช็คเฉพาะตอนที่จะส่ง updateGeneralInfo จริง — ถ้าผู้ใช้แก้แค่ราคา variant
  // ก็ไม่ควรโดนบล็อกเพราะสินค้าเก่าเผอิญมี description ว่าง
  if (generalChanged) {
    if (!name.trim()) blockers.push({ tab: "general", text: "ต้องกรอกชื่อสินค้า" });
    if (!description.trim()) blockers.push({ tab: "general", text: "ต้องกรอกรายละเอียดสินค้า" });
    if (description.length > 255)
      blockers.push({ tab: "general", text: "รายละเอียดต้องไม่เกิน 255 ตัวอักษร" });
    if (categoryId === "")
      blockers.push({ tab: "general", text: "ต้องเลือกหมวดหมู่อย่างน้อย 1 รายการ" });
  }
  variantDiff.forEach((d) => {
    if (d.needsReason)
      blockers.push({ tab: "variants", text: `ต้องระบุเหตุผลที่แก้สต็อกของ "${d.v.name}"` });
    if (d.stockInvalid)
      blockers.push({ tab: "variants", text: `สต็อกของ "${d.v.name}" ต้องเป็นตัวเลขมากกว่า 0` });
    if (d.priceInvalid)
      blockers.push({ tab: "variants", text: `ราคาของ "${d.v.name}" ต้องเป็นตัวเลขมากกว่า 0` });
    if (d.twin)
      blockers.push({
        tab: "variants",
        text: `เปิดขาย "${d.v.name}" ไม่ได้ — ตัวเลือกซ้ำกับ "${d.twin.name}" ที่เปิดขายอยู่`,
      });
  });

  /** แปลงสิ่งที่เปลี่ยนเป็นรายการ API call */
  const buildOps = (): SaveOp[] => {
    if (!product) return [];
    const ops: SaveOp[] = [];
    if (generalChanged) {
      ops.push({
        label: "ข้อมูลทั่วไป",
        run: () =>
          adminProductService.updateGeneralInfo(product.id, {
            name: name.trim(),
            description: description.trim(),
            category_ids: [Number(categoryId)],
          } as UpdateProductGeneralInfoRequest),
        // เก็บค่าตามที่อยู่ในฟอร์ม (ยังไม่ trim) ไม่งั้นช่องว่างท้ายชื่อจะค้างเป็น "ยังไม่บันทึก"
        commit: () => commitBase({ name, description, categoryId }),
      });
    }
    if (activeChanged) {
      ops.push({
        label: "สถานะสินค้า",
        run: () =>
          adminProductService.setProductActive(product.id, {
            is_active: isActive,
          } as SetProductActiveRequest),
        commit: () => commitBase({ isActive }),
      });
    }
    if (productImagesChanged) {
      ops.push({
        label: "รูปภาพสินค้า",
        run: () =>
          adminProductService.updateProductImages(product.id, { image_urls: productImages }),
        commit: () => commitBase({ images: productImages }),
      });
    }
    variantDiff.forEach((d) => {
      const draft = d.draft;
      if (!draft) return;
      if (d.price) {
        const price = parseFloat(draft.price);
        ops.push({
          label: `ราคา "${d.v.name}"`,
          run: () =>
            adminProductService.updateVariantPrice(product.id, d.v.id, {
              new_price: price,
            } as UpdateVariantPriceRequest),
          commit: () => commitVariant(d.v.id, { price }),
        });
      }
      if (d.stock) {
        const stock = parseInt(draft.newStock);
        ops.push({
          label: `สต็อก "${d.v.name}"`,
          run: () =>
            adminProductService.adjustStock(product.id, d.v.id, {
              new_stock: stock,
              reason: draft.stockReason.trim(),
            } as AdjustStockRequest),
          commit: () => {
            commitVariant(d.v.id, { stock });
            // เหตุผลนี้ถูกบันทึกคู่กับการปรับครั้งนี้แล้ว — ปรับอีกครั้งต้องกรอกเหตุผลใหม่
            setDraft(d.v.id, { stockReason: "" });
          },
        });
      }
      if (d.active) {
        ops.push({
          label: `สถานะ "${d.v.name}"`,
          run: () =>
            adminProductService.setVariantActive(product.id, d.v.id, {
              is_active: draft.is_active,
            } as SetVariantActiveRequest),
          commit: () => commitVariant(d.v.id, { is_active: draft.is_active }),
          // สลับตัวที่ตัวเลือกเหมือนกัน (ปิด A เปิด B) ในครั้งเดียว: ถ้าเปิด B ถึงก่อน backend จะไม่รับ
          first: !draft.is_active,
        });
      }
      if (d.images) {
        ops.push({
          label: `รูปภาพ "${d.v.name}"`,
          run: () =>
            adminProductService.updateVariantImages(product.id, d.v.id, {
              image_urls: draft.images,
            }),
          commit: () => commitVariant(d.v.id, { image_urls: draft.images }),
        });
      }
    });
    return ops;
  };

  const save = async (): Promise<SaveResult> => {
    if (!product) return { status: "noop" };
    if (blockers.length > 0) {
      // คืน tab ที่ติดปัญหาไปด้วย ฝั่ง UI จะได้พาผู้ใช้ไปแท็บนั้นเลย ไม่ต้องให้ไล่หาเอง
      return { status: "blocked", tab: blockers[0].tab, text: blockers[0].text };
    }
    const allOps = buildOps();
    if (allOps.length === 0) return { status: "noop" };
    const firstOps = allOps.filter((o) => o.first);
    const ops = [...firstOps, ...allOps.filter((o) => !o.first)];

    setSaving(true);
    // allSettled (ไม่ใช่ all): ถ้ามีบางตัวพัง ต้องรู้ว่าตัวไหนสำเร็จตัวไหนไม่สำเร็จ
    // ไม่งั้นจะรายงานว่า "บันทึกไม่สำเร็จ" ทั้งที่ 4 ใน 5 ผ่านไปแล้ว
    const runAll = (list: SaveOp[]) => Promise.allSettled(list.map((o) => o.run()));
    const results = await runAll(firstOps);
    results.push(...(await runAll(ops.slice(firstOps.length))));
    const failed = ops.filter((_, i) => results[i].status === "rejected");
    const succeeded = ops.filter((_, i) => results[i].status === "fulfilled");
    succeeded.forEach((o) => o.commit());
    setSaving(false);

    if (failed.length === 0) return { status: "ok", count: ops.length };

    const firstErr = results.find((r) => r.status === "rejected") as
      | PromiseRejectedResult
      | undefined;
    return {
      status: "error",
      savedCount: succeeded.length,
      text:
        succeeded.length > 0
          ? `บันทึกสำเร็จ ${succeeded.length} รายการ แต่ไม่สำเร็จ: ${failed
              .map((o) => o.label)
              .join(", ")}`
          : toUserMessage(
              firstErr?.reason,
              `บันทึกไม่สำเร็จ: ${failed.map((o) => o.label).join(", ")}`
            ),
    };
  };

  return {
    // ค่าในฟอร์ม
    name, setName,
    description, setDescription,
    categoryId, setCategoryId,
    isActive, setIsActive,
    productImages, setProductImages,
    drafts, setDraft, updateVariantImages,
    // ผลการเทียบกับของเดิม
    variants,
    variantDiff,
    productImagesChanged,
    generalCount,
    imagesCount,
    variantsCount,
    totalChanges,
    // การบันทึก
    saving,
    save,
  };
}
