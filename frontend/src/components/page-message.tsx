import type { ReactNode } from "react";

interface PageMessageProps {
  icon: string;
  title: string;
  text: string;
  children: ReactNode; // ปุ่มหรือลิงก์ให้ไปต่อ ห้ามเป็นทางตัน
}

/** ข้อความเต็มหน้า สำหรับหน้าที่ไม่มีเนื้อหาให้แสดง (404, error) */
export function PageMessage({ icon, title, text, children }: PageMessageProps) {
  return (
    <div className="flex flex-col items-center justify-center min-h-[60vh] gap-4 text-center">
      <div className="w-20 h-20 rounded-full bg-surface-container-low flex items-center justify-center">
        <span className="material-symbols-outlined text-5xl text-outline">{icon}</span>
      </div>
      <h1 className="text-2xl font-black text-on-surface">{title}</h1>
      <p className="text-sm text-on-surface-variant thai-line-height max-w-md">{text}</p>
      <div className="flex flex-wrap justify-center gap-3 mt-2">{children}</div>
    </div>
  );
}

export const primaryActionClass =
  "editorial-gradient text-white text-sm font-bold px-6 py-3 rounded-xl";
export const secondaryActionClass =
  "bg-surface-container-highest text-on-surface text-sm font-bold px-6 py-3 rounded-xl";
