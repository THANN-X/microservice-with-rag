"""ProductEventConsumer: retry → DLQ → commit และไม่ข้าม message ที่พัง

ใช้ consumer/vector store ปลอมทั้งหมด ไม่ต้องมี Kafka หรือ Qdrant
event loop จริงรันใน thread แยก เพราะ consumer เรียก vector store ผ่าน run_coroutine_threadsafe
"""

import asyncio
import json
import threading

import pytest

from app.adapter.messaging import kafka_consumer
from app.adapter.messaging.dead_letter import DeadLetterPublishError
from app.adapter.messaging.kafka_consumer import ProductEventConsumer
from app.adapter.messaging.retry import PermanentError, RetryPolicy
from app.core.domain.models import ProductDocument, VariantInfo

TOPIC = "product.events"


class FakeMessage:
    def __init__(self, offset, event_type, body, key=b"42"):
        self._offset = offset
        self._value = body if isinstance(body, bytes) else json.dumps(body).encode()
        self._headers = [("EventType", event_type.encode())] if event_type else []
        self._key = key

    def topic(self):
        return TOPIC

    def partition(self):
        return 0

    def offset(self):
        return self._offset

    def key(self):
        return self._key

    def value(self):
        return self._value

    def headers(self):
        return self._headers

    def error(self):
        return None


class FakeConsumer:
    """partition เดียว อ่านตาม position เหมือน Kafka จริง — seek ย้าย position, commit แค่จดไว้"""

    def __init__(self, messages, on_drained):
        self._messages = {m.offset(): m for m in messages}
        self._position = min(self._messages)
        self._on_drained = on_drained
        self.commits: list[int] = []
        self.seeks: list[int] = []
        self.closed = False

    def subscribe(self, topics):
        assert topics == [TOPIC]

    def poll(self, timeout):
        msg = self._messages.get(self._position)
        if msg is None:
            self._on_drained()
            return None
        self._position += 1
        return msg

    def seek(self, tp):
        self.seeks.append(tp.offset)
        self._position = tp.offset

    def commit(self, msg, asynchronous):
        assert asynchronous is False
        self.commits.append(msg.offset())

    def close(self):
        self.closed = True


class FakeVectorStore:
    def __init__(self, products=None):
        self.products: dict[int, ProductDocument] = dict(products or {})
        self.get_failures = 0  # จำนวนครั้งถัดไปที่ get_product จะโยน error (จำลอง Qdrant สะดุด)
        self.upsert_failures = 0
        self.upserts: list[ProductDocument] = []

    async def get_product(self, product_id):
        if self.get_failures:
            self.get_failures -= 1
            raise ConnectionError("qdrant unavailable")
        return self.products.get(product_id)

    async def upsert_product(self, product, embedding):
        if self.upsert_failures:
            self.upsert_failures -= 1
            raise ConnectionError("qdrant unavailable")
        self.upserts.append(product)
        self.products[product.product_id] = product

    async def delete_product(self, product_id):
        self.products.pop(product_id, None)


class FakeEmbedding:
    def embed(self, text):
        return [0.0]


class FakeDLQ:
    def __init__(self, failures=0):
        self.failures = failures
        self.published: list[tuple[int, BaseException, int]] = []

    def publish(self, consumer, msg, cause, attempts):
        assert consumer == "ai"
        if self.failures:
            self.failures -= 1
            raise DeadLetterPublishError("kafka unavailable")
        self.published.append((msg.offset(), cause, attempts))


@pytest.fixture
def loop():
    loop = asyncio.new_event_loop()
    thread = threading.Thread(target=loop.run_forever, daemon=True)
    thread.start()
    yield loop
    loop.call_soon_threadsafe(loop.stop)
    thread.join(timeout=5)
    loop.close()


def run(loop, messages, store, dlq, stop_after_sleeps=None):
    """รัน consume loop จนอ่าน message หมด คืน (consumer ปลอม, เวลาที่สั่งรอทั้งหมด)"""
    sleeps: list[float] = []

    def fake_sleep(seconds):
        sleeps.append(seconds)
        return stop_after_sleeps is not None and len(sleeps) >= stop_after_sleeps

    consumer = None

    def factory(config):
        nonlocal consumer
        assert config["enable.auto.commit"] is False
        consumer = FakeConsumer(messages, on_drained=c._stop_event.set)
        return consumer

    c = ProductEventConsumer(
        vector_store=store,
        embedding=FakeEmbedding(),
        dlq=dlq,
        policy=RetryPolicy(),
        consumer_factory=factory,
        sleep=fake_sleep,
    )
    c._loop = loop
    c._consume_loop()
    assert consumer.closed
    return consumer, sleeps


def product_42():
    return ProductDocument(
        product_id=42,
        name="เสื้อยืด",
        description="cotton",
        categories=["เสื้อผ้า"],
        variants=[VariantInfo(variant_id=7, sku="TS-M", name="M", price=199.0, stock=5)],
    )


def test_transient_error_is_retried_then_committed(loop):
    store = FakeVectorStore()
    store.upsert_failures = 2
    dlq = FakeDLQ()

    consumer, sleeps = run(
        loop, [FakeMessage(10, "PRODUCT_CREATED", {"product_id": 42, "name": "A"})], store, dlq
    )

    assert sleeps == [0.5, 1.0]
    assert [p.product_id for p in store.upserts] == [42]
    assert dlq.published == []
    assert consumer.commits == [10]


def test_failed_message_goes_to_dlq_before_next_offset_is_committed(loop):
    # เคสที่เคยทำสินค้าหาย: offset 10 พัง offset 11 สำเร็จ → commit 11 ทับตัวที่พังไปเงียบๆ
    store = FakeVectorStore()
    store.upsert_failures = 4  # พังครบทั้ง 4 ครั้งของ offset 10 พอดี
    dlq = FakeDLQ()
    messages = [
        FakeMessage(10, "PRODUCT_CREATED", {"product_id": 42, "name": "A"}),
        FakeMessage(11, "PRODUCT_CREATED", {"product_id": 43, "name": "B"}, key=b"43"),
    ]

    consumer, sleeps = run(loop, messages, store, dlq)

    assert sleeps == [0.5, 1.0, 2.0]
    assert [(offset, attempts) for offset, _, attempts in dlq.published] == [(10, 4)]
    assert isinstance(dlq.published[0][1], ConnectionError)
    assert consumer.commits == [10, 11]
    assert [p.product_id for p in store.upserts] == [43]


@pytest.mark.parametrize(
    "event_type, body",
    [
        ("PRODUCT_CREATED", b"not-json"),
        ("PRODUCT_CREATED", b"\xff\xfe"),
        ("PRODUCT_CREATED", [1, 2]),
        (None, {"product_id": 42}),  # ไม่มี event type ทั้ง header และ body
        ("PRODUCT_CREATED", {"name": "no id"}),
        ("STOCK_UPDATED", {"product_id": 42, "variant_id": 7}),  # ไม่มี new_stock
        ("STOCK_ADJUSTED", {"product_id": 99, "variant_id": 1, "new_stock": 3}),  # ไม่มีสินค้า
        ("STOCK_ADJUSTED", {"product_id": 42, "variant_id": 999, "new_stock": 3}),  # ไม่มี variant
    ],
)
def test_permanent_error_goes_to_dlq_without_retry(loop, event_type, body):
    store = FakeVectorStore({42: product_42()})
    dlq = FakeDLQ()

    consumer, sleeps = run(loop, [FakeMessage(10, event_type, body)], store, dlq)

    assert sleeps == []
    assert len(dlq.published) == 1
    offset, cause, attempts = dlq.published[0]
    assert (offset, attempts) == (10, 1)
    assert isinstance(cause, PermanentError)
    assert consumer.commits == [10]


def test_unknown_event_type_is_committed_without_parsing(loop):
    dlq = FakeDLQ()
    consumer, _ = run(
        loop, [FakeMessage(10, "SOMETHING_ELSE", b"not-json")], FakeVectorStore(), dlq
    )

    assert dlq.published == []
    assert consumer.commits == [10]


def test_dlq_failure_rewinds_to_same_message(loop):
    store = FakeVectorStore()
    dlq = FakeDLQ(failures=2)
    messages = [
        FakeMessage(10, "PRODUCT_CREATED", b"not-json"),
        FakeMessage(11, "PRODUCT_CREATED", {"product_id": 43, "name": "B"}, key=b"43"),
    ]

    consumer, sleeps = run(loop, messages, store, dlq)

    # เขียน DLQ ไม่ได้ 2 รอบ → seek กลับ offset 10 ทั้งสองรอบ, รอ 1s → 2s
    assert consumer.seeks == [10, 10]
    assert sleeps == [1.0, 2.0]
    # offset 11 ต้องไม่ถูก commit ก่อน 10 เข้า DLQ สำเร็จ
    assert [offset for offset, _, _ in dlq.published] == [10]
    assert consumer.commits == [10, 11]


def test_stop_during_backoff_does_not_commit_or_dead_letter(loop):
    store = FakeVectorStore()
    store.upsert_failures = 10
    dlq = FakeDLQ()

    consumer, sleeps = run(
        loop,
        [FakeMessage(10, "PRODUCT_CREATED", {"product_id": 42, "name": "A"})],
        store,
        dlq,
        stop_after_sleeps=1,
    )

    assert sleeps == [0.5]
    assert dlq.published == []
    assert consumer.commits == []


def test_qdrant_read_error_does_not_overwrite_existing_product(loop):
    # เดิม get_product กลืน error เป็น None → สร้าง document ใหม่ไม่มี variant แล้วเขียนทับของเดิม
    store = FakeVectorStore({42: product_42()})
    store.get_failures = 1
    dlq = FakeDLQ()

    consumer, sleeps = run(
        loop,
        [FakeMessage(10, "PRODUCT_INFO_UPDATED", {"product_id": 42, "name": "เสื้อยืดใหม่"})],
        store,
        dlq,
    )

    assert sleeps == [0.5]
    assert len(store.upserts) == 1
    saved = store.upserts[0]
    assert saved.name == "เสื้อยืดใหม่"
    assert [v.variant_id for v in saved.variants] == [7]
    assert saved.categories == ["เสื้อผ้า"]
    assert consumer.commits == [10]


class HangingFirstUpsertStore(FakeVectorStore):
    """upsert ครั้งแรกค้าง (จำลอง Qdrant ช้า) จนถูก cancel — ถ้าไม่ถูก cancel มันจะเขียนข้อมูลชุดแรกทีหลัง"""

    def __init__(self, products=None):
        super().__init__(products)
        self.calls = 0
        self.stale_cancelled = threading.Event()

    async def upsert_product(self, product, embedding):
        self.calls += 1
        if self.calls == 1:
            try:
                await asyncio.sleep(30)
            except asyncio.CancelledError:
                self.stale_cancelled.set()
                raise
        await super().upsert_product(product, embedding)


def test_timed_out_upsert_is_cancelled_before_retry(loop, monkeypatch):
    monkeypatch.setattr(kafka_consumer, "QDRANT_WRITE_TIMEOUT", 0.05)
    store = HangingFirstUpsertStore()

    consumer, sleeps = run(
        loop,
        [FakeMessage(10, "PRODUCT_CREATED", {"product_id": 42, "name": "A"})],
        store,
        FakeDLQ(),
    )

    assert sleeps == [0.5]
    assert store.stale_cancelled.wait(timeout=5)
    # ตัวที่ค้างไม่ได้เขียนอะไรลงไป — เหลือแค่ upsert จากรอบ retry
    assert len(store.upserts) == 1
    assert consumer.commits == [10]


class HangingReadStore(FakeVectorStore):
    async def get_product(self, product_id):
        await asyncio.sleep(30)


def test_timeout_tells_the_dlq_what_timed_out(loop, monkeypatch):
    # TimeoutError ของ Python ไม่มีข้อความ — เดิม log และ header dlq-error ว่างเปล่าตอน Qdrant ค้าง
    monkeypatch.setattr(kafka_consumer, "QDRANT_READ_TIMEOUT", 0.05)
    dlq = FakeDLQ()

    consumer, sleeps = run(
        loop,
        [FakeMessage(10, "STOCK_UPDATED", {"product_id": 42, "variant_id": 7, "new_stock": 1})],
        HangingReadStore(),
        dlq,
    )

    assert sleeps == [0.5, 1.0, 2.0]
    assert [(offset, attempts) for offset, _, attempts in dlq.published] == [(10, 4)]
    assert str(dlq.published[0][1]) == "Qdrant call timed out after 0.05s"
    assert consumer.commits == [10]


def test_variant_active_change_is_applied(loop):
    store = FakeVectorStore({42: product_42()})
    consumer, _ = run(
        loop,
        [
            FakeMessage(
                10,
                "PRODUCT_VARIANT_ACTIVE_CHANGED",
                {"product_id": 42, "variant_id": 7, "is_active": False},
            )
        ],
        store,
        FakeDLQ(),
    )

    assert store.products[42].variants[0].is_active is False
    assert consumer.commits == [10]


@pytest.mark.parametrize("event_type", ["STOCK_UPDATED", "STOCK_ADJUSTED"])
def test_sold_out_stock_is_saved_as_zero(loop, event_type):
    # 0 เป็น falsy — ถ้าเลือกค่าด้วย `or` ของหมดจะกลายเป็น "ไม่มี new_stock" แล้วเข้า DLQ
    store = FakeVectorStore({42: product_42()})
    dlq = FakeDLQ()

    consumer, _ = run(
        loop,
        [
            FakeMessage(
                10, event_type, {"product_id": 42, "variant_id": 7, "old_stock": 5, "new_stock": 0}
            )
        ],
        store,
        dlq,
    )

    assert store.products[42].variants[0].stock == 0
    assert dlq.published == []
    assert consumer.commits == [10]


def at(second):
    # รูปแบบเดียวกับ time.Time ของ Go: ทศนิยม 9 หลัก
    return f"2026-12-23T10:00:{second:02d}.123456789+07:00"


STOCK = "STOCK_UPDATED"
PRICE = "PRODUCT_PRICE_CHANGED"
ACTIVE = "PRODUCT_VARIANT_ACTIVE_CHANGED"
ADDED = "PRODUCT_VARIANT_ADDED"


@pytest.mark.parametrize(
    "events, expected",
    [
        ([(STOCK, 1, {"new_stock": 3}), (STOCK, 2, {"new_stock": 0})], {"stock": 0}),
        # ProductPriceChangedEvent ฝั่ง Go ไม่มี json tag คีย์จึงเป็นตัวใหญ่
        ([(PRICE, 1, {"NewPrice": 150.0}), (PRICE, 2, {"NewPrice": 120.0})], {"price": 120.0}),
        (
            [(ACTIVE, 1, {"is_active": True}), (ACTIVE, 2, {"is_active": False})],
            {"is_active": False},
        ),
        (
            [
                (ADDED, 1, {"name": "M", "price": 199.0, "stock": 5}),
                (ACTIVE, 2, {"is_active": False}),
                (STOCK, 3, {"new_stock": 0}),
                (PRICE, 4, {"NewPrice": 120.0}),
            ],
            {"is_active": False, "stock": 0, "price": 120.0},
        ),
    ],
    ids=["stock", "price", "active", "variant added"],
)
def test_event_delivered_twice_does_not_bring_back_the_old_value(loop, events, expected):
    # outbox ส่งซ้ำได้: ส่งขึ้น Kafka แล้วแต่ MarkAsSent พัง รอบหน้าตัวแรกถูกส่งอีกครั้งตามหลังตัวใหม่
    store = FakeVectorStore({42: product_42()})
    bodies = []
    for event_type, second, fields in events:
        time_key = "OccurredAt" if event_type == PRICE else "occurred_at"
        ids = {"product_id": 42, "variant_id": 7}
        bodies.append((event_type, {**ids, **fields, time_key: at(second)}))
    messages = [FakeMessage(10 + i, t, body) for i, (t, body) in enumerate([*bodies, bodies[0]])]

    consumer, _ = run(loop, messages, store, FakeDLQ())

    saved = store.products[42].variants[0]
    assert {name: getattr(saved, name) for name in expected} == expected
    assert consumer.commits == [m.offset() for m in messages]


def test_product_closed_then_old_event_again_stays_closed(loop):
    store = FakeVectorStore({42: product_42()})
    opened = {"product_id": 42, "is_active": True, "occurred_at": at(1)}
    closed = {"product_id": 42, "is_active": False, "occurred_at": at(2)}
    messages = [
        FakeMessage(10 + i, "PRODUCT_ACTIVE_CHANGED", body)
        for i, body in enumerate([opened, closed, opened])
    ]

    run(loop, messages, store, FakeDLQ())

    assert store.products[42].is_active is False


def test_price_event_does_not_block_an_earlier_stock_event(loop):
    # เวลาของแต่ละช่องแยกกัน ใช้ร่วมกันแล้ว stock ที่มาช้ากว่าราคาจะหาย
    store = FakeVectorStore({42: product_42()})
    ids = {"product_id": 42, "variant_id": 7}
    messages = [
        FakeMessage(10, PRICE, {**ids, "NewPrice": 120.0, "OccurredAt": at(5)}),
        FakeMessage(11, STOCK, {**ids, "new_stock": 0, "occurred_at": at(4)}),
    ]

    run(loop, messages, store, FakeDLQ())

    saved = store.products[42].variants[0]
    assert (saved.price, saved.stock) == (120.0, 0)


def test_unreadable_time_is_dead_lettered(loop):
    store = FakeVectorStore({42: product_42()})
    dlq = FakeDLQ()
    body = {"product_id": 42, "variant_id": 7, "new_stock": 0, "occurred_at": "yesterday"}

    run(loop, [FakeMessage(10, STOCK, body)], store, dlq)

    assert isinstance(dlq.published[0][1], PermanentError)


def test_retry_policy_backoff():
    policy = RetryPolicy()
    assert [policy.backoff(n) for n in range(1, 7)] == [0.5, 1.0, 2.0, 4.0, 5.0, 5.0]
