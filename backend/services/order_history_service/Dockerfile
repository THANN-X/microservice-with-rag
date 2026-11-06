FROM golang:1.25.4-alpine AS builder

WORKDIR /app

COPY backend/pkg ./pkg

COPY backend/services/order_history_service ./services/order_history_service

WORKDIR /app/services/order_history_service

# WHY cache mount? COPY ข้างบน copy ทั้งโฟลเดอร์ แก้โค้ดบรรทัดเดียว layer นี้ก็พัง แล้วต้องโหลด library ใหม่หมด
#     (วัดจริง: แก้คอมเมนต์ 1 บรรทัด → build 102s, เป็น go mod download 69.5s)
#     cache mount เก็บ module กับผล compile ไว้นอก layer → ใช้ซ้ำข้าม build ได้แม้ layer พัง และไม่ติดไปใน image
RUN --mount=type=cache,target=/go/pkg/mod go mod download

RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -o main ./cmd

# WHY alpine pin เวอร์ชัน (ไม่ใช่ latest)? build ซ้ำได้ผลเหมือนเดิม และยังมี busybox wget ให้ healthcheck ใน compose
# WHY ไม่มี target dev? dev กับ prod ใช้ image เดียวกัน (hot reload ของ Go ใน Docker บน Windows ไม่เสถียร ดู README)
FROM alpine:3.22 AS prod

# WHY non-root? ถ้ามีช่องโหว่ให้รันคำสั่งใน container ได้ ผู้โจมตีจะได้แค่สิทธิ์ user ธรรมดา
#     แก้ binary / ลงเครื่องมือเพิ่มด้วย apk ไม่ได้ และถ้าหลุดออกจาก container ก็ไม่ใช่ root บน host
# WHY UID ตัวเลข? orchestrator (เช่น k8s runAsNonRoot) เช็คได้ว่าไม่ใช่ 0 จากตัวเลขเท่านั้น
RUN addgroup -S -g 10001 app && adduser -S -D -H -u 10001 -G app app

WORKDIR /app

# binary เป็นของ root (อ่าน/รันได้ แต่ user app เขียนทับไม่ได้)
COPY --from=builder /app/services/order_history_service/main .

USER 10001:10001

EXPOSE 3006

CMD [ "./main" ]
