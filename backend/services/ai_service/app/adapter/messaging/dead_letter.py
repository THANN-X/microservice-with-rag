"""Dead-letter queue — รูปแบบเดียวกับ backend/pkg/messaging/dlq.go

ชื่อ topic และ header ต้องตรงกับฝั่ง Go ทุกตัว เครื่องมือ replay/ดู DLQ จะได้ใช้ร่วมกันได้
"""

from dataclasses import dataclass
from datetime import datetime, timezone
from typing import Protocol

from confluent_kafka import KafkaError, Message, Producer

HEADER_ORIGINAL_TOPIC = "dlq-original-topic"
HEADER_ORIGINAL_PARTITION = "dlq-original-partition"
HEADER_ORIGINAL_OFFSET = "dlq-original-offset"
HEADER_CONSUMER = "dlq-consumer"
HEADER_ERROR = "dlq-error"
HEADER_ATTEMPTS = "dlq-attempts"
HEADER_FAILED_AT = "dlq-failed-at"


def dead_letter_topic(topic: str) -> str:
    """product.events → product.events.dlq"""
    return topic + ".dlq"


@dataclass
class DeadLetter:
    topic: str
    key: bytes | None
    value: bytes | None
    headers: list[tuple[str, bytes]]


def build_dead_letter(
    consumer: str, msg: Message, cause: BaseException, attempts: int, failed_at: datetime
) -> DeadLetter:
    # header เดิม (EventType, EventID) ติดไปด้วยเสมอ → replay กลับ topic เดิมได้ทันที
    headers = [(k, v) for k, v in (msg.headers() or []) if v is not None]
    headers += [
        (HEADER_ORIGINAL_TOPIC, msg.topic().encode()),
        (HEADER_ORIGINAL_PARTITION, str(msg.partition()).encode()),
        (HEADER_ORIGINAL_OFFSET, str(msg.offset()).encode()),
        (HEADER_CONSUMER, consumer.encode()),
        # exception บางตัวไม่มีข้อความ → ใช้ชื่อ type แทน อย่างน้อยรู้ว่าพังแบบไหน
        (HEADER_ERROR, (str(cause) or type(cause).__name__).encode()),
        (HEADER_ATTEMPTS, str(attempts).encode()),
        # RFC3339 แบบเดียวกับ time.RFC3339 ของ Go เมื่อเป็น UTC
        (
            HEADER_FAILED_AT,
            failed_at.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ").encode(),
        ),
    ]
    return DeadLetter(
        topic=dead_letter_topic(msg.topic()),
        # key เดิมทำให้ event ของสินค้าเดียวกันลง partition เดียวกันใน DLQ → replay ได้ตามลำดับ
        key=msg.key() or None,
        value=msg.value(),
        headers=headers,
    )


class DeadLetterPublisher(Protocol):
    def publish(self, consumer: str, msg: Message, cause: BaseException, attempts: int) -> None:
        """เขียนลง DLQ ให้สำเร็จ หรือโยน exception — ห้ามคืนเฉยๆ ถ้ายังไม่แน่ใจว่าเขียนแล้ว"""
        ...


class DeadLetterPublishError(Exception):
    pass


class KafkaDeadLetterPublisher:
    """ส่งแบบรอผล (flush) เพราะต้องรู้ให้แน่ว่าเขียน DLQ สำเร็จก่อนจะ commit offset ต้นทาง"""

    def __init__(self, brokers: str, timeout: float = 10.0):
        self._producer = Producer(
            {
                "bootstrap.servers": brokers,
                "acks": "all",  # WHY: DLQ คือที่พักสุดท้ายของ message ห้ามหาย
            }
        )
        self._timeout = timeout

    def publish(self, consumer: str, msg: Message, cause: BaseException, attempts: int) -> None:
        letter = build_dead_letter(consumer, msg, cause, attempts, datetime.now(timezone.utc))
        delivery_error: list[KafkaError] = []

        def on_delivery(err, _msg):
            if err is not None:
                delivery_error.append(err)

        self._producer.produce(
            letter.topic,
            value=letter.value,
            key=letter.key,
            headers=letter.headers,
            on_delivery=on_delivery,
        )
        remaining = self._producer.flush(self._timeout)
        if remaining > 0:
            # WHY purge? ถ้าปล่อยค้างในคิว librdkafka จะส่งต่อเองทีหลัง แล้วรอบ retry ก็ส่งอีกก้อน
            #     → DLQ ซ้ำหลายก้อนต่อ message เดียวตอน Kafka ล่มนาน (ซ้ำได้บ้างถ้ามันส่งไปแล้วจริงตอน purge)
            self._producer.purge()
            self._producer.poll(0)  # เรียก delivery callback ของก้อนที่ purge ให้หมดคิว
            raise DeadLetterPublishError(
                f"timed out after {self._timeout}s writing to {letter.topic}"
            )
        if delivery_error:
            raise DeadLetterPublishError(f"write to {letter.topic}: {delivery_error[0]}")

    def close(self) -> None:
        self._producer.flush(self._timeout)
