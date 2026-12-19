/**
 * prepare-standalone.mjs — รันอัตโนมัติหลัง `npm run build` (postbuild)
 *
 * Why: output: "standalone" ให้ server.js กับ node_modules ที่จำเป็นใน .next/standalone
 *      แต่ไม่ copy ไฟล์ static (.next/static) และ public/ ไปให้ ถ้าขาดสองอย่างนี้
 *      HTML ยังขึ้น แต่ JS/CSS ทุกไฟล์ตอบ error (Next 16.3 ตอบ 500) → หน้าไม่มี style กดอะไรไม่ได้
 *      → ต้อง copy ไปไว้ข้าง server.js เอง
 * Why เป็น script node? ใช้ได้ทั้ง Windows และ Linux (cp -r ใช้บน Windows ไม่ได้)
 *      และ Dockerfile ใช้ผลเดียวกัน → copy แค่ .next/standalone ก็ครบ
 */
import { cpSync, existsSync } from "node:fs";

const standalone = ".next/standalone";

if (!existsSync(`${standalone}/server.js`)) {
  console.error(`prepare-standalone: ${standalone}/server.js not found — is output: "standalone" set?`);
  process.exit(1);
}

cpSync(".next/static", `${standalone}/.next/static`, { recursive: true });

// ตอนนี้โปรเจกต์ยังไม่มี public/ แต่ถ้าเพิ่มทีหลังจะถูก copy ไปด้วยโดยไม่ต้องแก้อะไร
if (existsSync("public")) {
  cpSync("public", `${standalone}/public`, { recursive: true });
}
