"""Kafka consumer adapter — consumes product events and indexes into vector store."""

import asyncio
import enum
import json
import logging
import threading
from collections.abc import Callable
from datetime import datetime

from confluent_kafka import Consumer, KafkaError, KafkaException, TopicPartition

from app.adapter.messaging.dead_letter import DeadLetterPublisher, dead_letter_topic
from app.adapter.messaging.retry import PermanentError, RetryPolicy
from app.config import settings
from app.core.domain.models import ProductDocument, VariantInfo
from app.core.port.embedding_port import EmbeddingPort
from app.core.port.vector_store_port import VectorStorePort

logger = logging.getLogger(__name__)

# ชื่อที่บันทึกลง header dlq-consumer — ตั้งแบบเดียวกับฝั่ง Go ("catalog", "order", ...)
CONSUMER_NAME = "ai"

# รอก่อนลองเขียน DLQ ใหม่ 1s → 2s → ... → 30s เหมือน backoff ตอน Kafka ล่มของฝั่ง Go
DLQ_RETRY_INITIAL = 1.0
DLQ_RETRY_MAX = 30.0

# เพดานเวลาต่อ call ไป Qdrant (วินาที) — ใช้แทน AttemptTimeout ของฝั่ง Go
QDRANT_READ_TIMEOUT = 5.0
QDRANT_WRITE_TIMEOUT = 10.0


class _Outcome(enum.Enum):
    DONE = "done"  # สำเร็จ หรือเข้า DLQ แล้ว → commit ได้
    STOPPED = "stopped"  # สั่งปิดระหว่างรอ retry → ห้าม commit
    DLQ_FAILED = "dlq_failed"  # เขียน DLQ ไม่ได้ → ห้าม commit และต้องอ่าน message นี้ใหม่


class ProductEventConsumer:
    """Consumes product.events from Kafka and keeps the vector store in sync.

    ลำดับเมื่อ handler โยน error (เหมือน backend/pkg/messaging/consumer.go):
      1. error ชั่วคราว → retry ตาม RetryPolicy (0.5s → 1s → 2s)
      2. PermanentError หรือ retry ครบแล้ว → ส่งเข้า product.events.dlq แล้ว commit ไปต่อ
      3. เขียน DLQ ไม่ได้ → ไม่ commit + seek กลับไปที่ offset เดิม → poll รอบหน้าได้ message เดิม

    WHY ห้ามแค่ log แล้วไปต่อ (แบบเดิม)?
      - commit(msg) บันทึก offset+1 ของทั้ง partition — commit message ถัดไปเท่ากับนับว่าตัวที่พังทำเสร็จแล้ว
      - ต่อให้ยังไม่ commit ตำแหน่งอ่านใน memory ก็ขยับไปแล้ว message ที่พังไม่กลับมาจนกว่าจะ restart
      → สินค้าตัวนั้นไม่เข้า vector store เลยโดยไม่มีใครรู้
    """

    def __init__(
        self,
        vector_store: VectorStorePort,
        embedding: EmbeddingPort,
        dlq: DeadLetterPublisher,
        policy: RetryPolicy = RetryPolicy(),
        consumer_factory: Callable[[dict], Consumer] = Consumer,
        sleep: Callable[[float], bool] | None = None,
    ):
        self._vector_store = vector_store
        self._embedding = embedding
        self._dlq = dlq
        self._policy = policy
        self._consumer_factory = consumer_factory
        self._stop_event = threading.Event()
        # sleep คืน True เมื่อถูกสั่งปิดระหว่างรอ — test ส่งตัวที่ไม่รอจริงเข้ามาแทน
        self._sleep = sleep or self._stop_event.wait
        self._thread: threading.Thread | None = None
        self._loop: asyncio.AbstractEventLoop | None = None
        self._handlers: dict[str, Callable[[dict], None]] = {
            "PRODUCT_CREATED": self._handle_product_created,
            "PRODUCT_INFO_UPDATED": self._handle_product_info_updated,
            "PRODUCT_VARIANT_ADDED": self._handle_variant_added,
            "PRODUCT_PRICE_CHANGED": self._handle_price_changed,
            "PRODUCT_DELETED": self._handle_product_deleted,
            "STOCK_ADJUSTED": self._handle_stock_adjusted,
            "STOCK_UPDATED": self._handle_stock_adjusted,
            "PRODUCT_ACTIVE_CHANGED": self._handle_product_active_changed,
            "PRODUCT_VARIANT_ACTIVE_CHANGED": self._handle_variant_active_changed,
            "PRODUCT_CATEGORIES_UPDATED": self._handle_product_categories_updated,
        }

    def start(self, loop: asyncio.AbstractEventLoop) -> None:
        self._loop = loop
        self._stop_event.clear()
        self._thread = threading.Thread(target=self._consume_loop, daemon=True)
        self._thread.start()
        logger.info("Kafka consumer started for topic: %s", settings.KAFKA_TOPIC)

    def stop(self) -> None:
        self._stop_event.set()
        if self._thread:
            self._thread.join(timeout=10)

    def _consume_loop(self) -> None:
        consumer = self._consumer_factory(
            {
                "bootstrap.servers": settings.KAFKA_BROKERS,
                "group.id": settings.KAFKA_GROUP_ID,
                "auto.offset.reset": "earliest",
                "enable.auto.commit": False,
            }
        )
        consumer.subscribe([settings.KAFKA_TOPIC])

        dlq_wait = DLQ_RETRY_INITIAL
        try:
            while not self._stop_event.is_set():
                msg = consumer.poll(timeout=1.0)
                if msg is None:
                    continue
                if msg.error():
                    if msg.error().code() == KafkaError._PARTITION_EOF:
                        continue
                    logger.error("Kafka error: %s", msg.error())
                    continue

                outcome = self._process(msg)
                if outcome is _Outcome.STOPPED:
                    # ไม่ commit → start รอบหน้า (หรือเจ้าของ partition คนใหม่) เริ่มที่ message นี้
                    break
                if outcome is _Outcome.DLQ_FAILED:
                    self._rewind(consumer, msg)
                    if self._sleep(dlq_wait):
                        break
                    dlq_wait = min(dlq_wait * 2, DLQ_RETRY_MAX)
                    continue

                dlq_wait = DLQ_RETRY_INITIAL
                self._commit(consumer, msg)
        finally:
            consumer.close()

    def _process(self, msg) -> _Outcome:
        max_attempts = max(self._policy.max_attempts, 1)
        attempts = 0
        while True:
            attempts += 1
            try:
                self._handle_message(msg)
                return _Outcome.DONE
            except Exception as e:
                err = e
            if isinstance(err, PermanentError) or attempts >= max_attempts:
                break

            wait = self._policy.backoff(attempts)
            logger.warning(
                "%s: handle failed, retrying in %.1fs (attempt %d/%d) topic=%s partition=%d offset=%d: %s",
                CONSUMER_NAME,
                wait,
                attempts,
                max_attempts,
                msg.topic(),
                msg.partition(),
                msg.offset(),
                err,
            )
            if self._sleep(wait):
                return _Outcome.STOPPED

        logger.error(
            "%s: giving up after %d attempt(s), sending to %s topic=%s partition=%d offset=%d: %s",
            CONSUMER_NAME,
            attempts,
            dead_letter_topic(msg.topic()),
            msg.topic(),
            msg.partition(),
            msg.offset(),
            err,
            # PermanentError มีข้อความบอกสาเหตุครบแล้ว traceback ยาวๆ ช่วยเฉพาะ error ที่ไม่คาดคิด
            exc_info=None if isinstance(err, PermanentError) else err,
        )
        try:
            self._dlq.publish(CONSUMER_NAME, msg, err, attempts)
        except Exception:
            logger.exception(
                "%s: publish to %s failed, will re-read topic=%s partition=%d offset=%d",
                CONSUMER_NAME,
                dead_letter_topic(msg.topic()),
                msg.topic(),
                msg.partition(),
                msg.offset(),
            )
            return _Outcome.DLQ_FAILED
        return _Outcome.DONE

    def _rewind(self, consumer, msg) -> None:
        """ย้ายตำแหน่งอ่านกลับไปที่ message นี้ — poll รอบหน้าจะได้ตัวเดิม ไม่ใช่ตัวถัดไป"""
        try:
            consumer.seek(TopicPartition(msg.topic(), msg.partition(), msg.offset()))
        except KafkaException as e:
            # partition ถูกย้ายไปตอน rebalance — offset นี้ยังไม่ถูก commit เจ้าของใหม่เริ่มที่ตัวนี้เองอยู่แล้ว
            logger.warning(
                "seek back to partition=%d offset=%d failed: %s", msg.partition(), msg.offset(), e
            )

    def _commit(self, consumer, msg) -> None:
        try:
            consumer.commit(msg, asynchronous=False)
        except KafkaException as e:
            # message ทำเสร็จแล้ว commit ไม่ติดแค่ทำให้อาจได้ซ้ำหลัง restart — upsert ทำซ้ำได้ไม่เสียหาย
            # WHY ไม่ปล่อยให้หลุดออกไป? exception นอก loop ฆ่า thread นี้ทิ้ง consumer เงียบไปทั้งตัว
            logger.warning("commit offset %d failed: %s", msg.offset(), e)

    def _handle_message(self, msg) -> None:
        # header มาก่อน: event ที่ไม่สนใจข้ามได้เลยโดยไม่ต้อง parse body
        event_type = self._header_event_type(msg)
        if event_type and event_type not in self._handlers:
            logger.debug("Ignoring event type: %s", event_type)
            return

        try:
            body = json.loads(msg.value().decode("utf-8"))
        except (ValueError, AttributeError) as e:
            # ValueError ครอบ JSONDecodeError + UnicodeDecodeError, AttributeError = value เป็น None
            raise PermanentError(f"invalid JSON payload: {e}") from e
        if not isinstance(body, dict):
            raise PermanentError(f"payload is {type(body).__name__}, expected JSON object")

        event_type = event_type or body.get("event_type")
        if not event_type:
            raise PermanentError("missing event type (no EventType header or event_type field)")

        handler = self._handlers.get(event_type)
        if handler:
            logger.info("Processing event: %s", event_type)
            handler(body)
        else:
            logger.debug("Ignoring event type: %s", event_type)

    @staticmethod
    def _header_event_type(msg) -> str | None:
        for key, value in msg.headers() or []:
            if key == "EventType" and value:
                return value.decode("utf-8")
        return None

    def _run_on_loop(self, coro, timeout: float):
        """รัน coroutine บน event loop หลักแล้วรอผล — หมดเวลาแล้วต้อง cancel ทิ้งเสมอ

        WHY ต้อง cancel? ถ้าปล่อยไว้มันยังวิ่งต่อเบื้องหลัง ระหว่างนั้น retry หรือ event ถัดไปของสินค้าเดียวกัน
            เขียนข้อมูลใหม่ลงไปแล้ว ตัวเก่าที่เพิ่งเสร็จทีหลังจะเขียนทับด้วยข้อมูลเก่า
        NOTE: cancel ได้แค่ฝั่งเรา request ที่ถึง Qdrant ไปแล้วยังทำงานต่อได้ — ลดโอกาส ไม่ได้กันได้ 100%
        """
        future = asyncio.run_coroutine_threadsafe(coro, self._loop)
        try:
            return future.result(timeout=timeout)
        except TimeoutError as e:
            future.cancel()
            # WHY สร้างใหม่? TimeoutError เดิมไม่มีข้อความ → log และ header dlq-error จะว่างเปล่า
            raise TimeoutError(f"Qdrant call timed out after {timeout:g}s") from e

    def _get_product_sync(self, product_id: int) -> ProductDocument | None:
        """None = ไม่มีสินค้านี้จริงๆ, error/timeout ของ Qdrant โยนออกไปให้ retry"""
        return self._run_on_loop(self._vector_store.get_product(product_id), QDRANT_READ_TIMEOUT)

    def _require_product(self, product_id: int, event: str) -> ProductDocument:
        product = self._get_product_sync(product_id)
        if not product:
            raise PermanentError(f"{event}: product {product_id} not found in vector store")
        return product

    @staticmethod
    def _require_variant(product: ProductDocument, variant_id: int, event: str) -> VariantInfo:
        for v in product.variants:
            if v.variant_id == variant_id:
                return v
        raise PermanentError(
            f"{event}: variant {variant_id} not found on product {product.product_id}"
        )

    @staticmethod
    def _occurred_at(body: dict) -> datetime | None:
        raw = body.get("occurred_at") or body.get("OccurredAt")
        if not raw:
            return None
        try:
            return datetime.fromisoformat(raw)
        except (TypeError, ValueError) as e:
            raise PermanentError(f"invalid occurred_at: {raw!r}") from e

    @staticmethod
    def _set_if_newer(
        target: ProductDocument | VariantInfo, name: str, value, occurred_at: datetime | None
    ) -> bool:
        """แก้ช่องเดียว เว้นแต่ช่องนั้นเคยรับ event ที่ใหม่กว่านี้ไปแล้ว คืน False ถ้าไม่ได้แก้

        WHY ลำดับใน Kafka ไม่พอ? outbox ของ product_service ส่งซ้ำได้: ส่ง stock=3 แล้ว MarkAsSent พัง
            → ส่ง stock=0 → รอบหน้าส่ง stock=3 อีกครั้ง → AI บอกว่ามีของทั้งที่หมดแล้ว
        WHY เวลาแยกแต่ละช่อง? เหมือน catalog_service: event ราคาที่ใหม่กว่าต้องไม่ทำให้ event stock ถูกทิ้ง
        NOTE: point เก่าที่ยังไม่มีเวลา และ event ที่ไม่มีเวลา ถือว่ารับได้ตามเดิม
        """
        last = target.updated_at.get(name)
        if occurred_at and last and occurred_at < datetime.fromisoformat(last):
            logger.info("Skipping stale %s from %s (already at %s)", name, occurred_at, last)
            return False
        setattr(target, name, value)
        if occurred_at:
            target.updated_at[name] = occurred_at.isoformat()
        return True

    def _handle_product_created(self, body: dict) -> None:
        self._handle_product_upsert(body)

    def _handle_product_info_updated(self, body: dict) -> None:
        self._handle_product_upsert(body)

    def _handle_product_upsert(self, body: dict) -> None:
        product_id = body.get("product_id") or body.get("ProductID")
        if not product_id:
            raise PermanentError("product upsert event payload missing product ID")

        name = body.get("name") or body.get("Name") or ""
        description = body.get("description") or body.get("Description") or ""

        product = self._get_product_sync(product_id)
        if product:
            product.name = name or product.name
            product.description = description or product.description
        else:
            product = ProductDocument(
                product_id=product_id,
                name=name,
                description=description,
            )
        self._embed_and_upsert(product)

    def _handle_variant_added(self, body: dict) -> None:
        product_id = body.get("product_id") or body.get("ProductID")
        variant_id = body.get("variant_id") or body.get("VariantID")
        if not product_id or not variant_id:
            raise PermanentError("PRODUCT_VARIANT_ADDED payload missing product_id or variant_id")

        product = self._require_product(product_id, "PRODUCT_VARIANT_ADDED")

        attrs = {}
        for attr in body.get("attributes", []):
            if isinstance(attr, dict) and "key" in attr:
                attrs[attr["key"]] = attr.get("value", "")

        # มีอยู่แล้ว = event นี้ถูกส่งซ้ำ ต้องแก้ตัวเดิม ไม่สร้างทับ ไม่งั้น variant ที่ปิดขายไปแล้วจะกลับมาเปิด
        variant = next((v for v in product.variants if v.variant_id == variant_id), None)
        if variant is None:
            variant = VariantInfo(variant_id=variant_id, sku="", name="", price=0.0, stock=0)
            product.variants.append(variant)

        variant.sku = body.get("sku") or body.get("Sku") or ""
        variant.name = body.get("name") or body.get("Name") or ""
        variant.attributes = attrs
        occurred_at = self._occurred_at(body)
        price = float(body.get("price") or body.get("Price") or 0.0)
        self._set_if_newer(variant, "price", price, occurred_at)
        stock = int(body.get("stock") or body.get("Stock") or 0)
        self._set_if_newer(variant, "stock", stock, occurred_at)

        self._embed_and_upsert(product)

    def _handle_price_changed(self, body: dict) -> None:
        product_id = body.get("product_id") or body.get("ProductID")
        variant_id = body.get("variant_id") or body.get("VariantID")
        new_price = body.get("new_price") or body.get("NewPrice") or 0.0
        if not product_id or not variant_id:
            raise PermanentError("PRODUCT_PRICE_CHANGED payload missing product_id or variant_id")

        logger.info(
            "Price changed for product %s variant %s: %s -> %s",
            product_id,
            variant_id,
            body.get("old_price") or body.get("OldPrice"),
            new_price,
        )

        product = self._require_product(product_id, "PRODUCT_PRICE_CHANGED")
        variant = self._require_variant(product, variant_id, "PRODUCT_PRICE_CHANGED")
        if self._set_if_newer(variant, "price", float(new_price), self._occurred_at(body)):
            self._embed_and_upsert(product)

    def _handle_product_deleted(self, body: dict) -> None:
        product_id = body.get("product_id") or body.get("ProductID")
        if not product_id:
            raise PermanentError("PRODUCT_DELETED payload missing product_id")
        try:
            self._run_on_loop(self._vector_store.delete_product(product_id), QDRANT_WRITE_TIMEOUT)
        except Exception:
            logger.exception("Failed to delete product %s", product_id)
            raise

    def _handle_stock_adjusted(self, body: dict) -> None:
        product_id = body.get("product_id") or body.get("ProductID")
        variant_id = body.get("variant_id") or body.get("VariantID")
        # WHY ไม่ใช้ `or` แบบ field อื่น? stock 0 (ของหมด) เป็น falsy จะถูกมองว่าไม่มีค่า
        new_stock = body.get("new_stock", body.get("NewStock"))
        if not product_id or not variant_id or new_stock is None:
            raise PermanentError(
                "STOCK_ADJUSTED/UPDATED payload missing product_id, variant_id or new_stock"
            )

        logger.info(
            "Stock adjusted/updated for product %s variant %s: %s -> %s",
            product_id,
            variant_id,
            body.get("old_stock", body.get("OldStock")),
            new_stock,
        )

        product = self._require_product(product_id, "STOCK_ADJUSTED/UPDATED")
        variant = self._require_variant(product, variant_id, "STOCK_ADJUSTED/UPDATED")
        if self._set_if_newer(variant, "stock", int(new_stock), self._occurred_at(body)):
            self._embed_and_upsert(product)

    def _handle_product_active_changed(self, body: dict) -> None:
        product_id = body.get("product_id") or body.get("ProductID")
        is_active = body.get("is_active")
        if is_active is None:
            is_active = body.get("IsActive", True)

        if not product_id:
            raise PermanentError("PRODUCT_ACTIVE_CHANGED payload missing product_id")

        product = self._require_product(product_id, "PRODUCT_ACTIVE_CHANGED")
        if self._set_if_newer(product, "is_active", bool(is_active), self._occurred_at(body)):
            self._embed_and_upsert(product)

    def _handle_variant_active_changed(self, body: dict) -> None:
        product_id = body.get("product_id") or body.get("ProductID")
        variant_id = body.get("variant_id") or body.get("VariantID")
        is_active = body.get("is_active")
        if is_active is None:
            is_active = body.get("IsActive", True)

        if not product_id or not variant_id:
            raise PermanentError(
                "PRODUCT_VARIANT_ACTIVE_CHANGED payload missing product_id or variant_id"
            )

        product = self._require_product(product_id, "PRODUCT_VARIANT_ACTIVE_CHANGED")
        variant = self._require_variant(product, variant_id, "PRODUCT_VARIANT_ACTIVE_CHANGED")
        if self._set_if_newer(variant, "is_active", bool(is_active), self._occurred_at(body)):
            self._embed_and_upsert(product)

    def _handle_product_categories_updated(self, body: dict) -> None:
        product_id = body.get("product_id") or body.get("ProductID")
        categories_data = body.get("categories") or body.get("Categories", [])
        if not product_id:
            raise PermanentError("PRODUCT_CATEGORIES_UPDATED payload missing product_id")

        product = self._require_product(product_id, "PRODUCT_CATEGORIES_UPDATED")

        categories = []
        for cat in categories_data:
            if isinstance(cat, dict):
                name = cat.get("name") or cat.get("Name")
                if name:
                    categories.append(name)

        product.categories = categories
        self._embed_and_upsert(product)

    def _embed_and_upsert(self, product: ProductDocument) -> None:
        text = product.to_embedding_text()
        embedding = self._embedding.embed(text)
        try:
            self._run_on_loop(
                self._vector_store.upsert_product(product, embedding), QDRANT_WRITE_TIMEOUT
            )
        except Exception:
            logger.exception("Failed to upsert product %s", product.product_id)
            raise
