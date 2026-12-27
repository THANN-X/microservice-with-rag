// WHAT: modal เดียวจบสำหรับแก้ไขสินค้า — รวม "แก้ไขสินค้า" กับ "จัดการรูปภาพ" ที่เคยแยกกัน
// WHY:  เดิมต้องเปิด-ปิด modal สองตัวเพื่อแก้สินค้าตัวเดียว และมีปุ่มบันทึกกระจาย 3-4 ปุ่ม
//       ถ้าลืมกดปุ่มใดปุ่มหนึ่งแล้วปิด ข้อมูลหายเงียบ
// HOW:  ตรรกะ draft/diff/save อยู่ใน useProductEditorDraft — ไฟล์นี้เหลือแค่ layout
//       กับการแปลงผลลัพธ์ของ save() เป็นข้อความบอกผู้ใช้
"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { ModalShell } from "@/components/admin/modal-shell";
import { ConfirmDialog } from "@/components/admin/confirm-dialog";
import { FormMessage } from "@/components/admin/form-message";
import { TabBar } from "@/components/admin/tab-bar";
import { useProductEditorDraft, type EditorTab } from "../_hooks/use-product-editor-draft";
import { EditorGeneralTab } from "./editor-general-tab";
import { EditorImagesTab } from "./editor-images-tab";
import { EditorVariantsTab } from "./editor-variants-tab";
import type { Attribute, Product } from "@/lib/types";

export function ProductEditorModal({
  open,
  product,
  initialTab,
  categories,
  attributes,
  onClose,
  onSaved,
  onDataChanged,
  onLateError,
  onSavingChange,
}: {
  open: boolean;
  product: Product | null;
  initialTab: EditorTab;
  categories: { id: number; label: string }[];
  attributes: Attribute[];
  onClose: () => void;
  /** เรียกเมื่อบันทึกสำเร็จ — page จะ refetch, ปิด modal แล้วโชว์ banner ข้อความนี้ */
  onSaved: (message: string) => void;
  /** DB เปลี่ยนแล้วแต่ modal ยังต้องเปิดต่อ (บันทึกได้บางส่วน / เพิ่ม variant ทั้งที่ยังมีค่าค้าง) — page จะ refetch อย่างเดียว */
  onDataChanged: () => void;
  /** บันทึกพังหลัง modal ปิดไปแล้ว — ในนี้ไม่มีที่ให้แสดงข้อความ page ต้องแสดงแทน */
  onLateError: (message: string) => void;
  /** เริ่ม/จบการบันทึกหรือเพิ่ม variant — ถูกเรียกตอนจบแม้ modal จะปิดไปก่อนแล้ว */
  onSavingChange: (saving: boolean) => void;
}) {
  const draft = useProductEditorDraft(product);
  const [tab, setTab] = useState<EditorTab>(initialTab);
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [showCloseConfirm, setShowCloseConfirm] = useState(false);
  // นับที่ modal ไม่ใช่ในตัว uploader — สลับแท็บแล้ว uploader ถูกถอดออก แต่รูปยังอัปอยู่
  const [pendingUploads, setPendingUploads] = useState(0);

  useEffect(() => {
    if (open) setTab(initialTab);
  }, [open, initialTab]);

  // เปลี่ยนสินค้าที่กำลังแก้ → ล้างข้อความของสินค้าตัวก่อนออก
  useEffect(() => setMsg(null), [product]);

  const { totalChanges } = draft;

  // ค่า ณ ตอนนี้ สำหรับโค้ดที่ทำงานต่อหลัง API ตอบ — ตัวแปรปกติจะเป็นค่าตอนที่กดปุ่ม
  // ไม่รู้ว่าระหว่างรอผู้ใช้ปิด modal หรือพิมพ์อะไรเพิ่มไปแล้ว
  const mountedRef = useRef(false);
  const totalChangesRef = useRef(0);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);
  useEffect(() => {
    totalChangesRef.current = totalChanges;
  }, [totalChanges]);

  const showError = (text: string) => {
    if (mountedRef.current) setMsg({ ok: false, text });
    else onLateError(text);
  };

  const handleVariantAdded = (text: string) => {
    if (mountedRef.current && totalChangesRef.current > 0) {
      // ยังมีค่าที่ไม่ได้บันทึก — ปิดตอนนี้ค่าพวกนั้นหาย
      setMsg({ ok: true, text: `${text} — จะเห็นในรายการนี้เมื่อเปิดสินค้าใหม่อีกครั้ง` });
      onDataChanged();
      return;
    }
    onSaved(text);
  };

  const requestClose = useCallback(() => {
    if (totalChanges > 0) {
      setShowCloseConfirm(true);
      return;
    }
    onClose();
  }, [totalChanges, onClose]);

  const handleSaveAll = async () => {
    onSavingChange(true);
    const result = await draft.save();
    onSavingChange(false);
    switch (result.status) {
      case "blocked":
        // พาไปแท็บที่ติดปัญหาให้เลย ไม่ต้องให้ผู้ใช้ไล่หาเอง
        setTab(result.tab);
        setMsg({ ok: false, text: result.text });
        break;
      case "noop":
        setMsg({ ok: true, text: "ไม่มีการเปลี่ยนแปลง" });
        break;
      case "ok":
        onSaved(`บันทึกการเปลี่ยนแปลง ${result.count} รายการเรียบร้อย`);
        break;
      case "error":
        showError(result.text);
        // DB เปลี่ยนไปแล้วบางส่วน — ไม่โหลดตารางใหม่ ปิดแล้วเปิดสินค้านี้อีกครั้งจะเห็นค่าเก่า
        if (result.savedCount > 0) onDataChanged();
        break;
    }
  };

  if (!product) return null;

  return (
    <>
      <ModalShell
        open={open}
        onClose={requestClose}
        size="3xl"
        title="แก้ไขสินค้า"
        subtitle={product.name}
        tabs={
          <TabBar
            active={tab}
            onChange={setTab}
            tabs={[
              { key: "general" as EditorTab, label: "ข้อมูลทั่วไป", badge: draft.generalCount },
              { key: "images" as EditorTab, label: "รูปภาพ", badge: draft.imagesCount },
              {
                key: "variants" as EditorTab,
                label: `Variants (${draft.variants.length})`,
                badge: draft.variantsCount,
              },
            ]}
          />
        }
        footer={
          <div className="space-y-3">
            {msg && <FormMessage ok={msg.ok} text={msg.text} />}
            <div className="flex items-center justify-between gap-4">
              <p className="text-xs text-secondary">
                {totalChanges > 0 ? (
                  <span className="font-medium text-amber-600">
                    มีการเปลี่ยนแปลง {totalChanges} รายการที่ยังไม่บันทึก
                  </span>
                ) : (
                  "ยังไม่มีการเปลี่ยนแปลง"
                )}
              </p>
              <div className="flex gap-3">
                <button
                  onClick={requestClose}
                  className="rounded-xl px-5 py-2.5 text-sm font-medium text-secondary hover:bg-surface-highest"
                >
                  ปิด
                </button>
                <button
                  onClick={handleSaveAll}
                  disabled={draft.saving || pendingUploads > 0 || totalChanges === 0}
                  className="gradient-primary rounded-xl px-5 py-2.5 text-sm font-semibold text-white shadow-lg shadow-primary/25 transition-all hover:shadow-xl disabled:opacity-50"
                >
                  {draft.saving
                    ? "กำลังบันทึก..."
                    : pendingUploads > 0
                      ? "รอรูปอัปโหลด..."
                      : "บันทึกการเปลี่ยนแปลง"}
                </button>
              </div>
            </div>
          </div>
        }
      >
        {tab === "general" && (
          <EditorGeneralTab
            name={draft.name}
            onNameChange={draft.setName}
            description={draft.description}
            onDescriptionChange={draft.setDescription}
            categoryId={draft.categoryId}
            onCategoryChange={draft.setCategoryId}
            categories={categories}
            isActive={draft.isActive}
            onActiveChange={draft.setIsActive}
          />
        )}

        {tab === "images" && (
          <EditorImagesTab
            productImages={draft.productImages}
            onProductImagesChange={draft.setProductImages}
            productImagesChanged={draft.productImagesChanged}
            variantDiff={draft.variantDiff}
            onVariantImagesChange={draft.updateVariantImages}
            onPendingChange={(delta) => setPendingUploads((n) => n + delta)}
          />
        )}

        {tab === "variants" && (
          <EditorVariantsTab
            // key: เปลี่ยนสินค้าแล้วฟอร์มเพิ่ม variant ต้องเริ่มใหม่ ไม่ค้างค่าของตัวก่อน
            key={product.id}
            productId={product.id}
            variantDiff={draft.variantDiff}
            onDraftChange={draft.setDraft}
            attributes={attributes}
            onVariantAdded={handleVariantAdded}
            onVariantAddError={showError}
            onSavingChange={onSavingChange}
          />
        )}
      </ModalShell>

      <ConfirmDialog
        open={showCloseConfirm}
        title="ปิดโดยไม่บันทึก?"
        message={`มีการเปลี่ยนแปลง ${totalChanges} รายการที่ยังไม่ได้บันทึก ถ้าปิดตอนนี้การแก้ไขทั้งหมดจะหายไป`}
        confirmLabel="ปิดโดยไม่บันทึก"
        cancelLabel="กลับไปแก้ไข"
        danger
        onConfirm={() => {
          setShowCloseConfirm(false);
          onClose();
        }}
        onCancel={() => setShowCloseConfirm(false)}
      />
    </>
  );
}
