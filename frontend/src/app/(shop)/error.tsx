"use client";

import { useEffect } from "react";
import Link from "next/link";
import { PageMessage, primaryActionClass, secondaryActionClass } from "@/components/page-message";

export default function ShopError({
  error,
  retry,
}: {
  error: Error & { digest?: string };
  retry: () => void;
}) {
  useEffect(() => {
    console.error(error);
  }, [error]);

  return (
    <PageMessage
      icon="error"
      title="หน้านี้มีปัญหา"
      text="เปิดหน้านี้ไม่สำเร็จ ลองใหม่อีกครั้ง ถ้ายังไม่ได้ให้กลับไปหน้าแรก"
    >
      <button type="button" onClick={() => retry()} className={primaryActionClass}>ลองใหม่</button>
      <Link href="/" className={secondaryActionClass}>กลับหน้าแรก</Link>
    </PageMessage>
  );
}
