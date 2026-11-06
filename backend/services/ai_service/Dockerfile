FROM python:3.12-slim AS builder

WORKDIR /app

# Install system dependencies for building
RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential \
    && rm -rf /var/lib/apt/lists/*

COPY backend/services/ai_service/requirements.txt .

# ลง torch แบบ CPU-only ก่อน requirements
# WHY: sentence-transformers ดึง torch มาเป็น dependency และ wheel ปกติบน PyPI
# พ่วง CUDA runtime มาด้วยราว 2.5GB ทั้งที่เรารัน inference บน CPU ล้วน
# ลงจาก index CPU ก่อน ทำให้ pip เห็นว่า torch ถูกติดตั้งแล้วและไม่ไปดึงตัว CUDA มาทับ
# ผลคือ image เล็กลงจาก ~8.8GB เหลือระดับ 2-3GB และ build เร็วขึ้นมาก
# WHY cache mount แทน --no-cache-dir? ถ้า layer cache หาย (python:3.12-slim เปลี่ยน, cache ถูกล้าง)
#     pip ต้องโหลด torch กับทุก package ใหม่หมด (เจอจริง: build 276s และ 482s)
#     cache mount เก็บ wheel ไว้นอก layer → ครั้งหน้าลงจากเครื่องตัวเอง และไม่ติดไปใน image เหมือน --no-cache-dir
RUN --mount=type=cache,target=/root/.cache/pip \
    pip install torch --index-url https://download.pytorch.org/whl/cpu

RUN --mount=type=cache,target=/root/.cache/pip \
    pip install -r requirements.txt

COPY backend/services/ai_service/ .

# Generate gRPC stubs from proto
RUN python -m app.generate_proto

# WHY compile ล่วงหน้า? ตอนรัน /app เป็นของ root แต่ process เป็น UID 10001 → เขียน __pycache__ ไม่ได้
#     ถ้าไม่ทำไว้ตรงนี้ Python ต้อง compile ไฟล์ .py ใหม่ทุกครั้งที่ container start
RUN python -m compileall -q /app

FROM python:3.12-slim AS prod

WORKDIR /app

# Install runtime dependencies
RUN apt-get update && apt-get install -y --no-install-recommends \
    libgomp1 \
    && rm -rf /var/lib/apt/lists/*

COPY --from=builder /usr/local/lib/python3.12/site-packages /usr/local/lib/python3.12/site-packages
COPY --from=builder /usr/local/bin /usr/local/bin
COPY --from=builder /app .

# WHY non-root? ถ้ามีช่องโหว่ให้รันคำสั่งใน container ได้ (เช่น lib parse input ผิด) ผู้โจมตีได้แค่สิทธิ์ user app
#     แก้โค้ดใน /app หรือ site-packages ไม่ได้ เพราะไฟล์พวกนั้นยังเป็นของ root
# WHY HF_HOME ย้ายออกจาก /root? user app เข้า /root ไม่ได้ (mode 700) → โหลด/เก็บโมเดลไม่ได้
#     สร้าง dir ไว้ใน image และให้ app เป็นเจ้าของ → volume ใหม่ที่ mount ทับจะได้ owner นี้ไปด้วย
RUN groupadd --system --gid 10001 app \
    && useradd --system --uid 10001 --gid app --create-home --home-dir /home/app app \
    && mkdir -p /home/app/.cache/huggingface \
    && chown -R app:app /home/app/.cache

ENV HF_HOME=/home/app/.cache/huggingface

USER 10001:10001

EXPOSE 50051 8000

CMD ["python", "-m", "app.main"]
