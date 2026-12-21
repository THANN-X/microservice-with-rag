"""Retry policy และ PermanentError — ชุดเดียวกับ backend/pkg/messaging/retry.go, errors.go"""

from dataclasses import dataclass


class PermanentError(Exception):
    """บอก consumer ว่า error นี้ retry ไปก็ไม่หาย ให้ส่งเข้า DLQ ทันที

    ใช้กับ: JSON ผิด, ไม่มี event type, payload ขาด field ที่ต้องใช้, สินค้า/variant ไม่มีใน vector store
    WHY สินค้าไม่มีถือเป็น permanent? event ของสินค้าเดียวกันอยู่ partition เดียวกัน (key = product id)
        ถ้า PRODUCT_CREATED มาไม่ถึง แปลว่ามันเข้า DLQ ไปแล้ว รอเท่าไหร่ก็ไม่มา → ต้อง replay จาก DLQ ตามลำดับ
    """


@dataclass(frozen=True)
class RetryPolicy:
    """จำนวนครั้งที่เรียก handler และเวลารอระหว่างรอบ

    TRADE-OFF: ระหว่าง retry partition นั้นหยุดรอ (default: backoff รวม 3.5s)
    แลกกับการรักษาลำดับ event ของสินค้าแต่ละตัวไว้
    NOTE: ไม่มี AttemptTimeout แบบฝั่ง Go เพราะ handler เป็น sync — เพดานเวลาอยู่ที่
          future.result(timeout=...) ของแต่ละ call ไป Qdrant แทน
    """

    max_attempts: int = 4  # รวมครั้งแรก
    initial_backoff: float = 0.5  # วินาที รอหลังพังครั้งแรก แล้วคูณ 2 ทุกรอบ
    max_backoff: float = 5.0

    def backoff(self, attempt: int) -> float:
        """เวลารอหลังพังครั้งที่ attempt (เริ่มที่ 1) → 0.5, 1, 2, 4, 5, 5, ..."""
        return min(self.initial_backoff * 2 ** (attempt - 1), self.max_backoff)
