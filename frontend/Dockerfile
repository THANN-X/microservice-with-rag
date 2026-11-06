# target ที่ใช้จริงมีสองตัว: dev (next dev + hot reload) และ prod (standalone) — compose เลือกผ่าน build.target

FROM node:22-alpine AS deps

WORKDIR /app

# WHY npm ci ในฐานะ node? stage dev ใช้ node_modules ชุดนี้ตรงๆ และรันเป็น node
#     ถ้า root เป็นเจ้าของ next dev จะเขียน cache ลง node_modules/.cache ไม่ได้
RUN chown node:node /app
USER node

COPY --chown=node:node package.json package-lock.json ./

RUN npm ci

# ---- dev: โค้ดมาจาก bind mount (docker-compose.override.yml) ไม่ได้ COPY เข้า image ----
FROM deps AS dev

# WHY สร้าง .next ไว้ก่อน? compose mount anonymous volume ทับ /app/.next
#     volume ใหม่จะได้เจ้าของจาก dir ใน image → ถ้าไม่มี dir นี้ volume จะเป็นของ root และ next dev เขียนไม่ได้
RUN mkdir -p .next

ENV NEXT_TELEMETRY_DISABLED=1

EXPOSE 3000

CMD ["npm", "run", "dev"]

# ---- prod: build ทุกอย่างลง image แล้วเหลือแค่ standalone ----
FROM node:22-alpine AS builder

WORKDIR /app

COPY --from=deps /app/node_modules ./node_modules
COPY . .

# WHY build args? Next.js ฝังค่าพวกนี้ลงใน bundle ตอน `next build` ไม่ได้อ่านตอนรัน
#     NEXT_PUBLIC_* ถูกแทนเป็น string ในโค้ดฝั่ง browser และ rewrites ใน next.config ถูกเขียนลง routes-manifest
#     ถ้าไม่ส่งเข้ามาตอน build → image ชี้ BFF ผิดที่ / ปุ่ม Google, Stripe, Cloudinary ใช้ไม่ได้ ต่อให้ตั้ง env ตอนรันก็ไม่ช่วย
ARG BFF_URL=http://bff-service-app:8080
ARG NEXT_PUBLIC_BFF_URL=http://localhost:8080
ARG NEXT_PUBLIC_GOOGLE_CLIENT_ID=
ARG NEXT_PUBLIC_STRIPE_PUBLISHABLE_KEY=
ARG NEXT_PUBLIC_CLOUDINARY_CLOUD_NAME=
ARG NEXT_PUBLIC_CLOUDINARY_UPLOAD_PRESET=

ENV BFF_URL=$BFF_URL \
    NEXT_PUBLIC_BFF_URL=$NEXT_PUBLIC_BFF_URL \
    NEXT_PUBLIC_GOOGLE_CLIENT_ID=$NEXT_PUBLIC_GOOGLE_CLIENT_ID \
    NEXT_PUBLIC_STRIPE_PUBLISHABLE_KEY=$NEXT_PUBLIC_STRIPE_PUBLISHABLE_KEY \
    NEXT_PUBLIC_CLOUDINARY_CLOUD_NAME=$NEXT_PUBLIC_CLOUDINARY_CLOUD_NAME \
    NEXT_PUBLIC_CLOUDINARY_UPLOAD_PRESET=$NEXT_PUBLIC_CLOUDINARY_UPLOAD_PRESET \
    NEXT_TELEMETRY_DISABLED=1

RUN npm run build

FROM node:22-alpine AS prod

WORKDIR /app

# BFF_URL ต้องมีตอนรันด้วย: server-fetch.ts (Server Components) อ่าน process.env.BFF_URL ตอน request
ARG BFF_URL=http://bff-service-app:8080
ENV NODE_ENV=production \
    NEXT_TELEMETRY_DISABLED=1 \
    BFF_URL=$BFF_URL \
    HOSTNAME=0.0.0.0 \
    PORT=3000

# WHY ไฟล์เป็นของ root แต่รันเป็น node? ถ้าโดนเจาะผ่าน server ผู้โจมตีแก้ server.js / bundle ไม่ได้
#     (เช่นแอบฝัง script ขโมย token ให้ผู้ใช้ทุกคน) เขียนได้แค่ .next/cache ที่ next/image ใช้เก็บรูปที่ย่อแล้ว
# postbuild (scripts/prepare-standalone.mjs) copy .next/static และ public/ (ถ้ามี) เข้า standalone ไว้แล้ว
COPY --from=builder /app/.next/standalone ./
RUN mkdir -p .next/cache && chown node:node .next/cache

# user node (UID 1000) มีมากับ image node:*-alpine อยู่แล้ว
USER node

EXPOSE 3000

CMD ["node", "server.js"]
