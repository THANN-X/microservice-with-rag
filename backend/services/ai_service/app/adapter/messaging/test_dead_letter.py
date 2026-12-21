"""build_dead_letter ต้องให้ผลรูปแบบเดียวกับ buildDeadLetterMessage ใน backend/pkg/messaging/dlq.go"""

from datetime import datetime, timedelta, timezone

from app.adapter.messaging.dead_letter import build_dead_letter
from app.adapter.messaging.retry import PermanentError


class Msg:
    def __init__(self, key=b"42", headers=None):
        self._key = key
        self._headers = headers

    def topic(self):
        return "product.events"

    def partition(self):
        return 2

    def offset(self):
        return 1234

    def key(self):
        return self._key

    def value(self):
        return b'{"product_id": 42}'

    def headers(self):
        return self._headers


def test_build_dead_letter_keeps_original_and_adds_dlq_headers():
    bangkok = timezone(timedelta(hours=7))
    failed_at = datetime(2026, 10, 28, 16, 30, 0, tzinfo=bangkok)
    msg = Msg(headers=[("EventType", b"PRODUCT_CREATED"), ("EventID", b"e-1")])

    letter = build_dead_letter("ai", msg, PermanentError("invalid JSON payload"), 1, failed_at)

    assert letter.topic == "product.events.dlq"
    assert letter.key == b"42"
    assert letter.value == b'{"product_id": 42}'
    assert letter.headers == [
        ("EventType", b"PRODUCT_CREATED"),
        ("EventID", b"e-1"),
        ("dlq-original-topic", b"product.events"),
        ("dlq-original-partition", b"2"),
        ("dlq-original-offset", b"1234"),
        ("dlq-consumer", b"ai"),
        ("dlq-error", b"invalid JSON payload"),
        ("dlq-attempts", b"1"),
        ("dlq-failed-at", b"2026-10-28T09:30:00Z"),  # แปลงเป็น UTC เสมอ
    ]


def test_build_dead_letter_without_key_or_headers():
    letter = build_dead_letter(
        "ai", Msg(key=b"", headers=None), ConnectionError("down"), 4, datetime.now(timezone.utc)
    )

    # key ว่าง → None ให้ partitioner กระจายเอง (ไม่ใช่ b"" ที่ hash ลง partition เดียวทุกตัว)
    assert letter.key is None
    assert letter.headers[0] == ("dlq-original-topic", b"product.events")
    assert ("dlq-attempts", b"4") in letter.headers


def test_cause_without_message_falls_back_to_its_type():
    letter = build_dead_letter("ai", Msg(), TimeoutError(), 4, datetime.now(timezone.utc))

    assert ("dlq-error", b"TimeoutError") in letter.headers
