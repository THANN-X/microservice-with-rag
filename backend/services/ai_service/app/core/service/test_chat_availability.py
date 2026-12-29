"""AI ต้องไม่เสนอของที่ปิดขาย และต้องรู้ว่าอะไรหมด

ใช้ Qdrant จริงของ qdrant-client แบบอยู่ในหน่วยความจำ ส่วน Gemini กับ embedding เป็นของปลอม
สิ่งที่ตรวจคือ context ที่ Gemini ได้รับ ไม่ใช่คำตอบของ Gemini
"""

import asyncio

import pytest
from langchain_core.language_models import BaseChatModel
from langchain_core.messages import AIMessage, AIMessageChunk
from langchain_core.outputs import ChatGeneration, ChatGenerationChunk, ChatResult
from qdrant_client import AsyncQdrantClient

from app.adapter.repository.qdrant_store import QdrantVectorStore
from app.config import settings
from app.core.domain.models import ChatRequest, ProductDocument, ProductResult, VariantInfo
from app.core.service import chat_service
from app.core.service.chat_service import ChatService

VECTOR = [1.0, 0.0, 0.0]


def variant(variant_id, name, price, stock, is_active=True):
    return VariantInfo(
        variant_id=variant_id, sku="", name=name, price=price, stock=stock, is_active=is_active
    )


def shirt(*variants, **kwargs):
    return ProductDocument(
        product_id=42, name="เสื้อยืด", description="cotton", variants=list(variants), **kwargs
    )


SOLD_OUT_S = variant(1, "S", 100.0, 0)
CLOSED_M = variant(2, "M", 50.0, 9, is_active=False)
ON_SALE_L = variant(3, "L", 250.0, 4)


class FakeGemini(BaseChatModel):
    answer: str = ""
    contexts: list = []

    @property
    def _llm_type(self):
        return "fake-gemini"

    def _generate(self, *args, **kwargs):
        raise NotImplementedError

    async def _agenerate(self, messages, stop=None, run_manager=None, **kwargs):
        message = AIMessage(content="FOLLOW_UP: เสื้อยืดตัวไหนถูกสุด")
        info = {"finish_reason": "STOP"}
        return ChatResult(generations=[ChatGeneration(message=message, generation_info=info)])

    async def _astream(self, messages, stop=None, run_manager=None, **kwargs):
        # เอาเฉพาะส่วนข้อมูลสินค้า ไม่งั้นคำว่า "สินค้าหมด" ในคำสั่งของ prompt จะทำให้เทสต์ผ่านเอง
        self.contexts.append(messages[0].content.split("--- ข้อมูลสินค้าจากระบบ ---\n")[1])
        yield ChatGenerationChunk(message=AIMessageChunk(content=self.answer))


class FakeEmbedding:
    def embed_batch(self, texts):
        return [VECTOR for _ in texts]


class Shop:
    def __init__(self, monkeypatch):
        monkeypatch.setattr(settings, "EMBEDDING_DIM", len(VECTOR))
        self.gemini = FakeGemini(contexts=[])
        monkeypatch.setattr(chat_service, "ChatGoogleGenerativeAI", lambda **kwargs: self.gemini)
        self.client = AsyncQdrantClient(":memory:")
        self.store = QdrantVectorStore(self.client)
        asyncio.run(self.store.ensure_collection())
        self.service = ChatService(vector_store=self.store, embedding=FakeEmbedding())

    def save(self, product):
        asyncio.run(self.store.upsert_product(product, VECTOR))

    def ask(self, message="มีเสื้อยืดไหม", answer="มี เสื้อยืด ค่ะ"):
        """คืน (context ที่ Gemini ได้รับ, id ของการ์ดสินค้า)"""
        self.gemini.answer = answer

        async def run():
            request = ChatRequest(message=message, session_id="s1")
            return [chunk async for chunk in self.service.chat(request)]

        chunks = asyncio.run(run())
        assert not [c for c in chunks if c.event_type == "error"]
        return self.gemini.contexts[-1], [i for c in chunks for i in c.product_ids]


@pytest.fixture
def shop(monkeypatch):
    return Shop(monkeypatch)


def test_context_shows_only_what_can_be_bought(shop):
    shop.save(shirt(SOLD_OUT_S, CLOSED_M, ON_SALE_L))

    context, cards = shop.ask()

    assert context.splitlines() == [
        "สินค้าที่เกี่ยวข้อง:",
        # ถูกสุดคือ M 50 บาทแต่ปิดขาย รองลงมาคือ S 100 บาทแต่หมด ราคาเริ่มต้นจึงต้องเป็นของ L
        "1. เสื้อยืด — cotton (ราคาเริ่มต้น 250.00 บาท)",
        "    - ตัวเลือก: S (ราคา 100.00 บาท, สินค้าหมด)",
        "    - ตัวเลือก: L (ราคา 250.00 บาท)",
    ]
    assert cards == [42]


def test_product_with_everything_sold_out_has_no_starting_price(shop):
    shop.save(shirt(SOLD_OUT_S))

    context, _ = shop.ask()

    assert "1. เสื้อยืด — cotton (สินค้าหมดทุกตัวเลือก)" in context
    assert "ราคาเริ่มต้น" not in context


def test_product_with_every_variant_closed_is_not_offered(shop):
    shop.save(shirt(CLOSED_M))

    context, cards = shop.ask()

    assert context == "ไม่พบสินค้าที่เกี่ยวข้องในระบบ"
    assert cards == []


def test_closed_product_is_not_offered(shop):
    shop.save(shirt(ON_SALE_L, is_active=False))

    assert shop.ask() == ("ไม่พบสินค้าที่เกี่ยวข้องในระบบ", [])


@pytest.mark.parametrize(
    "now",
    [shirt(ON_SALE_L, is_active=False), shirt(variant(3, "L", 250.0, 4, is_active=False)), None],
    ids=["product closed", "variant closed", "product deleted"],
)
def test_follow_up_forgets_product_closed_since_the_last_answer(shop, now):
    # สินค้าที่ปิดขายหายจากผลค้นหาแล้ว จึงถูกหยิบจากที่จำไว้ในเทิร์นก่อนแทน ซึ่งเป็นข้อมูลตอนยังขายอยู่
    shop.save(shirt(ON_SALE_L))
    shop.ask()

    if now:
        shop.save(now)
    else:
        asyncio.run(shop.store.delete_product(42))
    context, cards = shop.ask("ตัวไหนถูกสุด")

    assert context == "ไม่พบสินค้าที่เกี่ยวข้องในระบบ"
    assert cards == []


def test_follow_up_sees_stock_that_ran_out_since_the_last_answer(shop, monkeypatch):
    shop.save(shirt(ON_SALE_L))
    shop.ask()

    # คำถามต่อเนื่องค้นไม่เจอเสื้อยืดเลย จึงเหลือแต่ของที่จำไว้
    monkeypatch.setattr(settings, "RAG_SCORE_THRESHOLD", 1.1)
    shop.save(shirt(variant(3, "L", 250.0, 0)))
    context, _ = shop.ask("ตัวไหนถูกสุด")

    assert "L (ราคา 250.00 บาท, สินค้าหมด)" in context


def test_variant_from_an_old_payload_is_still_offered():
    # ไม่มี is_active / stock = ไม่รู้ ไม่ใช่ปิดขายหรือหมด ถ้าเดาว่าปิด สินค้าเก่าทั้งร้านจะหายจากแชท
    old = {"variant_id": 7, "name": "M", "price": 199.0, "attributes": {}}
    product = ProductResult(42, "เสื้อยืด", "cotton", 199.0, 0.9, [old, {**old, "stock": None}])

    context = ChatService._build_context(ChatService._drop_inactive([product]))

    assert "ราคาเริ่มต้น 199.00 บาท" in context
    assert context.count("ตัวเลือก: M (ราคา 199.00 บาท)") == 2
    assert "สินค้าหมด" not in context
