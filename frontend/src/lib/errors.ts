/**
 * errors.ts — แปลง error จากชั้น API ให้เป็นข้อความที่โชว์ผู้ใช้ได้
 *
 * What: ดึงข้อความ error ที่ "อ่านรู้เรื่อง" ออกมาโชว์ผู้ใช้
 * Why:  api.ts โยน Error ที่อาจเป็นข้อความจาก backend (ใช้ได้) หรือ
 *       เป็น string เชิงเทคนิคอย่าง "Request failed: 500" / "Unauthorized" (ไม่ควรโชว์)
 * How:  กรองตัวเชิงเทคนิคออกด้วย regex แล้ว fallback เป็นข้อความที่เราเขียนเองแทน
 */

/** pattern ของข้อความที่มาจากชั้น transport — ไม่มีความหมายกับผู้ใช้ปลายทาง */
const TECHNICAL_MESSAGE = /^(Request failed|Unauthorized|Failed to fetch|NetworkError)/i;

export function toUserMessage(err: unknown, fallback: string): string {
  if (!(err instanceof Error) || !err.message) return fallback;
  return TECHNICAL_MESSAGE.test(err.message) ? fallback : err.message;
}

/** ต้องตรงกับกฎ min=8 ใน auth_service (user_dto.go, password_dto.go) */
export const MIN_PASSWORD_LENGTH = 8;

/** ข้อความที่ auth_service และ BFF ตอบเป็นภาษาอังกฤษ → ข้อความที่ลูกค้าอ่านรู้เรื่อง */
const AUTH_MESSAGES: Record<string, string> = {
  "invalid credentials": "อีเมลหรือรหัสผ่านไม่ถูกต้อง",
  "email already exists": "อีเมลนี้สมัครไว้แล้ว กรุณาเข้าสู่ระบบ",
  "incorrect old password": "รหัสผ่านปัจจุบันไม่ถูกต้อง",
  "Google email is not verified": "บัญชี Google นี้ยังไม่ได้ยืนยันอีเมล",
  "too many requests, please slow down": "มีการใช้งานถี่เกินไป กรุณารอสักครู่แล้วลองใหม่",
};

/**
 * What: ข้อความ error ของฟอร์มบัญชี (login, สมัคร, โปรไฟล์)
 * Why:  ข้อความที่ไม่รู้จักต้องไม่โชว์ดิบๆ เพราะเมื่อข้อมูลไม่ผ่านกฎ auth_service ส่งข้อความของ Go มา เช่น
 *       "Validation failed: Key: 'CreateUserRequest.Password' Error:Field validation for ..."
 * @param invalid ใช้เมื่อข้อมูลที่กรอกไม่ผ่านกฎของ server
 */
export function toAuthMessage(err: unknown, fallback: string, invalid: string = fallback): string {
  const message = err instanceof Error ? err.message : "";
  if (message.startsWith("Validation failed")) return invalid;
  return AUTH_MESSAGES[message] ?? fallback;
}

/**
 * What: บอกลูกค้าที่เข้าด้วย Google ครั้งแรก ทั้งที่อีเมลนี้เคยสมัครด้วยรหัสผ่านไว้
 * Why:  auth_service ยกเลิกรหัสเดิม เพราะคนสมัครไว้อาจไม่ใช่เจ้าของอีเมล ถ้าไม่บอก ลูกค้าจะงงว่ารหัสเดิมใช้ไม่ได้
 */
export const PASSWORD_RESET_NOTICE =
  "ยืนยันอีเมลกับ Google แล้ว ถ้าเคยตั้งรหัสผ่านไว้ รหัสเดิมใช้ไม่ได้อีก ครั้งต่อไปให้เข้าด้วยปุ่ม Google";
