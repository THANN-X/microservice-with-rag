/**
 * safe-callback.ts — ตรวจปลายทางที่จะพาผู้ใช้ไปหลัง login
 *
 * What: คืนปลายทางเดิมถ้ายังอยู่ในเว็บเรา ไม่งั้นคืน "/"
 * Why:  callbackUrl มาจาก URL ซึ่งใครก็แต่งได้ เช่น /login?callbackUrl=https://evil.test
 *       → login ที่ร้านจริงแล้วถูกพาไปเว็บปลอมที่หลอกให้กรอกรหัสซ้ำ (open redirect)
 * How:  ให้ URL parser ตัวเดียวกับเบราว์เซอร์แปลก่อน แล้วค่อยเทียบ origin
 *       เช็คแค่ "ขึ้นต้นด้วย /" ไม่พอ เพราะ //evil.test และ /\evil.test ก็พาออกนอกเว็บ
 *
 * Why ห้าม path ที่ขึ้นต้นด้วย "//" ด้วย? — "/.//evil.test" ผ่านการเทียบ origin
 *      แต่ path ที่แปลแล้วคือ "//evil.test" ถ้ามีใครเอาไปใช้ต่อโดยไม่มี origin จะกลายเป็นออกนอกเว็บ
 */
export function safeCallbackUrl(raw: string | null, origin: string): string {
  if (!raw) return "/";
  try {
    const { href } = new URL(raw, origin);
    return href.startsWith(`${origin}/`) && !href.startsWith(`${origin}//`) ? href : "/";
  } catch {
    return "/";
  }
}
