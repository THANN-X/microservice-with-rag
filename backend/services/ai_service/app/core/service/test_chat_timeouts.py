"""Gemini ล่มหรือค้างแล้วแชทต้องเลิกรอในเวลาที่กำหนด — ใช้ Gemini ปลอมทั้งหมด ไม่มีการเรียก API จริง"""

import asyncio
import time

import grpc
import pytest
from google.ai.generativelanguage_v1beta import GenerativeServiceAsyncClient
from google.ai.generativelanguage_v1beta.services.generative_service.transports import (
    GenerativeServiceGrpcAsyncIOTransport,
)
from langchain_core.language_models import BaseChatModel
from langchain_core.messages import AIMessage, AIMessageChunk, HumanMessage
from langchain_core.outputs import ChatGeneration, ChatGenerationChunk, ChatResult

from app.config import Settings, settings
from app.core.domain.models import ChatRequest
from app.core.service import chat_service
from app.core.service.chat_service import ChatService

GEMINI_SERVICE = "google.ai.generativelanguage.v1beta.GenerativeService"


class SlowGemini(BaseChatModel):
    """รอตามวินาทีที่ตั้งไว้ก่อนตอบแต่ละชิ้น"""

    rewrite_delay: float = 0
    chunk_delays: list = [0]
    cancelled: list = []

    @property
    def _llm_type(self):
        return "slow-gemini"

    def _generate(self, *args, **kwargs):
        raise NotImplementedError

    async def _wait(self, call, seconds):
        try:
            await asyncio.sleep(seconds)
        except asyncio.CancelledError:
            self.cancelled.append(call)
            raise

    async def _agenerate(self, messages, stop=None, run_manager=None, **kwargs):
        await self._wait("rewrite", self.rewrite_delay)
        message = AIMessage(content="FOLLOW_UP: คำถามที่เขียนใหม่")
        return ChatResult(generations=[ChatGeneration(message=message)])

    async def _astream(self, messages, stop=None, run_manager=None, **kwargs):
        for i, delay in enumerate(self.chunk_delays):
            await self._wait("answer", delay)
            yield ChatGenerationChunk(message=AIMessageChunk(content=str(i)))


class FakeEmbedding:
    def __init__(self):
        self.queries = []

    def embed_batch(self, texts):
        self.queries.append(texts)
        return [[0.0]] * len(texts)


class FakeStore:
    async def search(self, **kwargs):
        return []


def new_service():
    return ChatService(vector_store=FakeStore(), embedding=FakeEmbedding())


def remember_a_turn(service):
    """ให้มีประวัติ คำถามถัดไปจึงผ่านตัวเขียนคำค้นใหม่ด้วย"""
    service._session_history("s1").extend([HumanMessage("มีหูฟังไหม"), AIMessage("มีค่ะ")])


async def ask(service):
    return [c async for c in service.chat(ChatRequest(message="สีอื่นล่ะ", session_id="s1"))]


def events(chunks):
    return [c.event_type for c in chunks]


@pytest.fixture
def slow(monkeypatch):
    fake = SlowGemini(cancelled=[])
    monkeypatch.setattr(chat_service, "ChatGoogleGenerativeAI", lambda **kwargs: fake)
    return fake


# --- ค้าง ---


def test_hanging_rewrite_falls_back_to_the_question(slow, monkeypatch):
    monkeypatch.setattr(settings, "CHAT_REWRITE_TIMEOUT_SECONDS", 0.1)
    slow.rewrite_delay = 60
    service = new_service()
    remember_a_turn(service)

    chunks = asyncio.run(asyncio.wait_for(ask(service), 5))
    assert events(chunks) == ["chunk", "done"]
    assert service._embedding.queries == [["สีอื่นล่ะ"]]
    assert slow.cancelled == ["rewrite"]


@pytest.mark.parametrize(
    ("chunk_delays", "expected"),
    [([60], ["error"]), ([0, 60], ["chunk", "error"])],
    ids=["before-first-chunk", "between-chunks"],
)
def test_hanging_answer_ends_with_the_error_message(slow, monkeypatch, chunk_delays, expected):
    monkeypatch.setattr(settings, "CHAT_ANSWER_IDLE_TIMEOUT_SECONDS", 0.1)
    slow.chunk_delays = chunk_delays
    service = new_service()

    chunks = asyncio.run(asyncio.wait_for(ask(service), 5))
    assert events(chunks) == expected
    assert "ระบบ AI มีปัญหาชั่วคราว" in chunks[-1].text_content
    assert slow.cancelled == ["answer"]  # เลิกเรียกจริง ไม่ใช่แค่เลิกฟัง
    assert service._history["s1"].messages == []


def test_long_answer_that_keeps_streaming_is_not_cut_off(slow, monkeypatch):
    monkeypatch.setattr(settings, "CHAT_ANSWER_IDLE_TIMEOUT_SECONDS", 0.5)
    slow.chunk_delays = [0.1] * 10

    started = time.monotonic()
    chunks = asyncio.run(ask(new_service()))
    assert time.monotonic() - started > 0.5  # ทั้งคำตอบนานกว่าเวลารอระหว่างชิ้น
    assert events(chunks) == ["chunk"] * 10 + ["done"]


def test_time_the_user_takes_to_read_does_not_count(slow, monkeypatch):
    monkeypatch.setattr(settings, "CHAT_ANSWER_IDLE_TIMEOUT_SECONDS", 0.1)
    slow.chunk_delays = [0, 0]

    async def read_slowly():
        received = []
        async for c in new_service().chat(ChatRequest(message="มีหูฟังไหม", session_id="s1")):
            received.append(c.event_type)
            await asyncio.sleep(0.2)
        return received

    assert asyncio.run(read_slowly()) == ["chunk", "chunk", "done"]


# --- 503: client จริงของ Google ต่อกับ server ปลอมในเครื่อง ---
# ต้องใช้ client จริง เพราะ retry ที่ทำให้แชทค้างอยู่ข้างใน client นั้นเอง


async def ask_real_client(respond):
    """ถามหนึ่งคำถามผ่าน client จริง แล้วคืน (chunks, รายชื่อ RPC ที่ server ได้รับ)"""
    requests = []

    async def generate(request, context):
        requests.append("rewrite")
        await respond(context)
        return b""

    async def stream(request, context):
        requests.append("answer")
        await respond(context)
        yield b""

    server = grpc.aio.server()
    handlers = {
        "GenerateContent": grpc.unary_unary_rpc_method_handler(generate),
        "StreamGenerateContent": grpc.unary_stream_rpc_method_handler(stream),
    }
    server.add_generic_rpc_handlers(
        (grpc.method_handlers_generic_handler(GEMINI_SERVICE, handlers),)
    )
    port = server.add_insecure_port("127.0.0.1:0")
    await server.start()
    try:
        async with grpc.aio.insecure_channel(f"127.0.0.1:{port}") as channel:
            service = new_service()
            transport = GenerativeServiceGrpcAsyncIOTransport(channel=channel)
            client = GenerativeServiceAsyncClient(transport=transport)
            service._llm.async_client_running = client
            service._rewriter_llm.async_client_running = client
            remember_a_turn(service)
            chunks = await asyncio.wait_for(ask(service), 20)
        return chunks, requests
    finally:
        await server.stop(0)


def test_overloaded_gemini_is_retried_once_then_reported(monkeypatch):
    monkeypatch.setattr(settings, "GOOGLE_API_KEY", "test-key")

    async def unavailable(context):
        await context.abort(grpc.StatusCode.UNAVAILABLE, "high demand")

    # LangChain รอ 2 วินาทีก่อนยิงซ้ำ test นี้จึงใช้เวลาราว 4 วินาที
    chunks, requests = asyncio.run(ask_real_client(unavailable))
    assert events(chunks) == ["error"]
    assert requests == ["rewrite", "rewrite", "answer", "answer"]


def test_silent_gemini_is_given_up_on_by_the_real_client(monkeypatch):
    monkeypatch.setattr(settings, "GOOGLE_API_KEY", "test-key")
    monkeypatch.setattr(settings, "CHAT_REWRITE_TIMEOUT_SECONDS", 0.5)
    monkeypatch.setattr(settings, "CHAT_ANSWER_IDLE_TIMEOUT_SECONDS", 0.5)
    cancelled = []

    async def hang(context):
        try:
            await asyncio.sleep(60)
        except asyncio.CancelledError:
            cancelled.append(True)
            raise

    chunks, requests = asyncio.run(ask_real_client(hang))
    assert events(chunks) == ["error"]
    assert requests == ["rewrite", "answer"]
    assert len(cancelled) == 2


# --- ค่าตั้ง ---


@pytest.mark.parametrize(
    "name", ["CHAT_REWRITE_TIMEOUT_SECONDS", "CHAT_ANSWER_IDLE_TIMEOUT_SECONDS"]
)
def test_timeouts_must_be_positive(name):
    with pytest.raises(ValueError):
        Settings(**{name: 0})


def test_default_timeouts_end_well_before_the_bff_does():
    # chatStreamTimeout = 2 นาที ใน backend/bff/internal/adapter/handler/chat_handler.go
    limits = Settings.model_fields
    total = (
        limits["CHAT_REWRITE_TIMEOUT_SECONDS"].default
        + limits["CHAT_ANSWER_IDLE_TIMEOUT_SECONDS"].default
    )
    assert total < 60
