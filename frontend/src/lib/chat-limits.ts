// ต้องตรงกับ CHAT_MAX_MESSAGE_CHARS ใน .env (BFF กับ ai_service อ่านจากที่นั่น)
// ถ้าไม่ตรงกันระบบไม่พัง: BFF ตอบ 400 พร้อมเพดานจริง แล้ว chatRejectionText แสดงตัวเลขนั้น
export const CHAT_MAX_MESSAGE_CHARS = 500;

function waitText(seconds: number): string {
  if (seconds < 60) return `${seconds} วินาที`;
  if (seconds < 3600) return `${Math.ceil(seconds / 60)} นาที`;
  return `${Math.ceil(seconds / 3600)} ชั่วโมง`;
}

/** ข้อความที่ผู้ใช้อ่านรู้เรื่อง เมื่อ BFF ปฏิเสธคำถาม หรือ null ถ้าเป็นปัญหาอื่น */
export async function chatRejectionText(res: Response): Promise<string | null> {
  // rate limiter รวมของ BFF ตอบเป็นข้อความธรรมดา ไม่ใช่ JSON
  const body = await res.json().catch(() => null);

  if (body?.code === "message_too_long") {
    return `ข้อความยาวเกินไปค่ะ พิมพ์ได้ไม่เกิน ${body.max_chars} ตัวอักษรนะคะ`;
  }
  if (res.status === 429) {
    const wait = body?.retry_after > 0 ? `อีกประมาณ ${waitText(body.retry_after)}` : "อีกสักครู่";
    return body?.code === "chat_day_limit"
      ? `วันนี้คุณใช้ผู้ช่วย AI ครบจำนวนแล้วค่ะ กลับมาถามใหม่ได้ใน${wait}นะคะ ระหว่างนี้ยังเลือกซื้อสินค้าได้ตามปกติค่ะ`
      : `ส่งข้อความเร็วเกินไปค่ะ ลองถามใหม่ใน${wait}นะคะ`;
  }
  return null;
}
