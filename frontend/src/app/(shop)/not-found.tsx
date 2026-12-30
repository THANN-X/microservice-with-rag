import Link from "next/link";
import { PageMessage, primaryActionClass, secondaryActionClass } from "@/components/page-message";

// ใช้เมื่อหน้าในร้านเรียก notFound() ตอนนี้มีหน้าสินค้าที่ไม่มีอยู่หรือปิดขายแล้ว
export default function ShopNotFound() {
  return (
    <PageMessage
      icon="search_off"
      title="ไม่พบสินค้านี้"
      text="สินค้าอาจเลิกขายแล้ว หรือลิงก์ไม่ถูกต้อง"
    >
      <Link href="/products" className={primaryActionClass}>ดูสินค้าทั้งหมด</Link>
      <Link href="/" className={secondaryActionClass}>กลับหน้าแรก</Link>
    </PageMessage>
  );
}
