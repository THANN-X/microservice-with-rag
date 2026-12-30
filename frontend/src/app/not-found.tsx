import type { Metadata } from "next";
import Link from "next/link";
import { PageMessage, primaryActionClass, secondaryActionClass } from "@/components/page-message";

export const metadata: Metadata = { title: "ไม่พบหน้านี้ | อนันตา" };

// ใช้กับ URL ที่ไม่มีอยู่เลย ซึ่งอยู่นอก layout ของร้าน จึงไม่มี navbar ต้องมีทางกลับเอง
export default function NotFound() {
  return (
    <div className="min-h-screen flex flex-col">
      <header className="px-8 py-6">
        <Link href="/" className="text-2xl font-black text-primary tracking-tight">อนันตา</Link>
      </header>
      <main className="flex-grow px-5">
        <PageMessage
          icon="explore_off"
          title="ไม่พบหน้านี้"
          text="ลิงก์อาจพิมพ์ผิด หรือหน้านี้ถูกย้ายไปแล้ว"
        >
          <Link href="/" className={primaryActionClass}>กลับหน้าแรก</Link>
          <Link href="/products" className={secondaryActionClass}>ดูสินค้าทั้งหมด</Link>
        </PageMessage>
      </main>
    </div>
  );
}
