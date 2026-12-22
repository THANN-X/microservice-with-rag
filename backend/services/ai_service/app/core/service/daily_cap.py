"""เพดานจำนวนคำถามต่อวันของผู้ใช้ทุกคนรวมกัน — ด่านสุดท้ายก่อนถึงค่า Gemini"""

from collections.abc import Callable
from datetime import date, datetime, timedelta, timezone

# ไทยไม่มี daylight saving จึงใช้ offset คงที่ได้ ไม่ต้องพึ่ง tzdata ซึ่ง image แบบ slim อาจไม่มี
BANGKOK = timezone(timedelta(hours=7))


def _bangkok_now() -> datetime:
    return datetime.now(BANGKOK)


class DailyCap:
    """นับคำถามของวันนี้ และเริ่มนับใหม่ตอนเที่ยงคืนเวลาไทย

    WHY นับคำถาม ไม่นับ token? จำนวน token รู้หลังเรียก Gemini ไปแล้ว ส่วนคำถามนับก่อนเรียกได้
    และความยาวข้อความกับ output token ถูกจำกัดไว้แล้ว คำถามหนึ่งข้อจึงมีราคาสูงสุดที่คำนวณได้

    NOTE: ตัวนับอยู่ในหน่วยความจำ restart แล้วกลับไปเริ่มที่ 0 และถ้ารันหลาย instance จะนับแยกกัน
    ไม่ต้องมี lock เพราะ try_acquire ไม่มี await ข้างใน จึงไม่ถูกแทรกกลางคันบน event loop เดียว
    """

    def __init__(self, limit: int, now: Callable[[], datetime] = _bangkok_now):
        self._limit = limit
        self._now = now
        self._day: date | None = None
        self.used = 0

    def try_acquire(self) -> bool:
        """จองสิทธิ์หนึ่งคำถาม คืน False ถ้าวันนี้เต็มแล้ว"""
        today = self._now().date()
        if today != self._day:
            self._day = today
            self.used = 0
        if self.used >= self._limit:
            return False
        self.used += 1
        return True
