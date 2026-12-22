"""คำถามต่อเนื่องต้องไม่ทำหัวข้อเดิมหาย และการเปลี่ยนเรื่องต้องไม่ลากหัวข้อเดิมมา

ใช้ Gemini ปลอม จึงทดสอบเฉพาะส่วนที่โค้ดเราตัดสินเอง คือสินค้าไหนเข้า context ของคำตอบ
ส่วนที่ว่า Gemini เขียนคำถามใหม่ถูกไหม ต้องลองกับของจริง
"""

import asyncio
from dataclasses import replace

import pytest
from langchain_core.language_models import BaseChatModel
from langchain_core.messages import AIMessage, AIMessageChunk
from langchain_core.outputs import ChatGeneration, ChatGenerationChunk, ChatResult

from app.core.domain.models import ChatRequest, ProductResult
from app.core.service import chat_service
from app.core.service.chat_service import ChatService


def product(product_id, name, price):
    return ProductResult(
        product_id=product_id, name=name, description="", min_price=price, relevance_score=0.6
    )


CHEAP_HEADPHONES = product(5, "ควอนตัม หูฟังไร้สาย", 400)
HEADPHONES = product(81, "ซีนิท หูฟังไร้สาย", 1800)
PHONE = product(92, "สมาร์ทโฟน พิกเซล", 12200)
KETTLE = product(70, "ไททัน กาต้มน้ำ", 500)

ASK_HEADPHONES = "มีหูฟังไร้สายไหมคะ"
ASK_CHEAPEST = "แล้วรุ่นไหนถูกที่สุด"
ASK_KETTLE = "แล้วกาต้มน้ำล่ะ"
RECOMMEND_HEADPHONES = "มี ควอนตัม หูฟังไร้สาย และ ซีนิท หูฟังไร้สาย ค่ะ"


class FakeGemini(BaseChatModel):
    """คืนคำถามที่เขียนใหม่ (_agenerate) และคำตอบ (_astream) ตามที่ตั้งไว้ พร้อมจด context ที่ได้รับ"""

    rewrite: str = "NEW"
    answer: str = ""
    contexts: list = []

    @property
    def _llm_type(self):
        return "fake-gemini"

    def _generate(self, *args, **kwargs):
        raise NotImplementedError

    async def _agenerate(self, messages, stop=None, run_manager=None, **kwargs):
        return ChatResult(generations=[ChatGeneration(message=AIMessage(content=self.rewrite))])

    async def _astream(self, messages, stop=None, run_manager=None, **kwargs):
        self.contexts.append(messages[0].content)
        yield ChatGenerationChunk(message=AIMessageChunk(content=self.answer))


class FakeEmbedding:
    def embed_batch(self, texts):
        return texts


class FakeStore:
    """embedding ปลอมคือตัวคำถามเอง จึงกำหนดผลค้นหาของแต่ละคำถามได้ตรงๆ"""

    def __init__(self):
        self.hits = {}

    async def search(self, query_embedding, **kwargs):
        return [replace(p) for p in self.hits.get(query_embedding, [])]


class Chat:
    def __init__(self, monkeypatch):
        self.gemini = FakeGemini(contexts=[])
        monkeypatch.setattr(chat_service, "ChatGoogleGenerativeAI", lambda **kwargs: self.gemini)
        self.store = FakeStore()
        self.service = ChatService(vector_store=self.store, embedding=FakeEmbedding())

    def ask(self, message, *, answer, rewrite="NEW"):
        """ส่งหนึ่งเทิร์น คืน (context ที่ AI ได้รับ, id ของการ์ดสินค้าที่ส่งให้หน้าเว็บ)"""
        self.gemini.rewrite, self.gemini.answer = rewrite, answer

        async def run():
            request = ChatRequest(message=message, session_id="s1")
            return [chunk async for chunk in self.service.chat(request)]

        chunks = asyncio.run(run())
        assert not [c for c in chunks if c.event_type == "error"]
        return self.gemini.contexts[-1], [i for c in chunks for i in c.product_ids]


@pytest.fixture
def chat(monkeypatch):
    chat = Chat(monkeypatch)
    chat.store.hits = {
        ASK_HEADPHONES: [HEADPHONES, CHEAP_HEADPHONES],
        ASK_CHEAPEST: [PHONE],
        "รุ่นไหนถูกที่สุด": [PHONE],
        ASK_KETTLE: [KETTLE],
    }
    chat.ask(ASK_HEADPHONES, answer=RECOMMEND_HEADPHONES)
    return chat


def test_follow_up_keeps_products_when_rewrite_loses_the_topic(chat):
    # เคสที่เจอจริง: "หูฟัง" หายจากคำถามที่เขียนใหม่ แล้วค้นได้แต่มือถือ
    context, cards = chat.ask(
        ASK_CHEAPEST, rewrite="FOLLOW_UP: รุ่นไหนถูกที่สุด", answer="ควอนตัม หูฟังไร้สาย 400 บาทค่ะ"
    )

    assert CHEAP_HEADPHONES.name in context
    assert HEADPHONES.name in context
    assert cards == [CHEAP_HEADPHONES.product_id]


def test_follow_up_adds_previous_products_the_search_missed(chat):
    rewrite = "หูฟังไร้สายรุ่นไหนถูกที่สุด"
    chat.store.hits[rewrite] = [HEADPHONES]

    context, _ = chat.ask(ASK_CHEAPEST, rewrite=f"FOLLOW_UP: {rewrite}", answer="ควอนตัมค่ะ")

    assert CHEAP_HEADPHONES.name in context
    assert context.count(HEADPHONES.name) == 1


def test_follow_up_prefers_fresh_search_result_over_remembered_one(chat):
    rewrite = "หูฟังไร้สายรุ่นไหนถูกที่สุด"
    chat.store.hits[rewrite] = [replace(CHEAP_HEADPHONES, min_price=350)]

    context, _ = chat.ask(ASK_CHEAPEST, rewrite=f"FOLLOW_UP: {rewrite}", answer="ควอนตัมค่ะ")

    assert "350.00" in context
    assert "400.00" not in context


def test_topic_switch_drops_previous_products(chat):
    context, cards = chat.ask(ASK_KETTLE, answer="มี ไททัน กาต้มน้ำ ค่ะ")

    assert KETTLE.name in context
    assert "หูฟัง" not in context
    assert cards == [KETTLE.product_id]


def test_follow_up_after_switch_uses_the_new_topic(chat):
    chat.ask(ASK_KETTLE, answer="มี ไททัน กาต้มน้ำ ค่ะ")

    context, _ = chat.ask(ASK_CHEAPEST, rewrite="FOLLOW_UP: รุ่นไหนถูกที่สุด", answer="ไททันค่ะ")

    assert KETTLE.name in context
    assert "หูฟัง" not in context


def test_switch_to_something_not_sold_forgets_previous_products(chat):
    chat.ask("ขายรถยนต์ไหม", answer="ไม่พบสินค้าค่ะ")

    context, _ = chat.ask("มีสีอื่นไหม", rewrite="FOLLOW_UP: รถยนต์มีสีอื่นไหม", answer="ไม่พบสินค้าค่ะ")

    assert "หูฟัง" not in context


def test_vague_answer_keeps_products_for_the_next_follow_up(chat):
    # คำตอบที่ไม่เอ่ยชื่อสินค้าไม่ได้แปลว่าเปลี่ยนเรื่อง
    chat.ask("ใช้ได้นานไหม", rewrite="FOLLOW_UP: หูฟังไร้สายใช้ได้นานไหม", answer="ราว 30 ชั่วโมงค่ะ")

    context, _ = chat.ask(ASK_CHEAPEST, rewrite="FOLLOW_UP: รุ่นไหนถูกที่สุด", answer="ควอนตัมค่ะ")

    assert CHEAP_HEADPHONES.name in context


@pytest.mark.parametrize(
    ("output", "expected"),
    [
        ("FOLLOW_UP: หูฟังรุ่นไหนถูกสุด\n", ("หูฟังรุ่นไหนถูกสุด", True)),
        ("FOLLOW_UP:", ("คำถามเดิม", True)),
        ("NEW", ("คำถามเดิม", False)),
        ("", ("คำถามเดิม", False)),
        ("ร้านเรามีหูฟังหลายรุ่นค่ะ", ("คำถามเดิม", False)),
    ],
)
def test_parse_rewrite(output, expected):
    assert ChatService._parse_rewrite(output, "คำถามเดิม") == expected
