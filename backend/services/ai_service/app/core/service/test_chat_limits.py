"""ทดสอบเพดานค่าใช้จ่ายของแชท โดยใช้ Gemini ปลอม — ไม่มีการเรียก API จริง"""

import asyncio
import logging
from datetime import datetime

import pytest
from google.api_core.exceptions import ResourceExhausted, ServiceUnavailable
from langchain_core.language_models import BaseChatModel
from langchain_core.messages import AIMessage, AIMessageChunk
from langchain_core.outputs import ChatGeneration, ChatGenerationChunk, ChatResult
from langchain_google_genai import ChatGoogleGenerativeAI

from app.config import Settings, settings
from app.core.domain.models import ChatRequest
from app.core.service import chat_service
from app.core.service.chat_service import (
    DAILY_CAP_MESSAGE,
    QUOTA_MESSAGE,
    TRUNCATED_NOTICE,
    ChatService,
)
from app.core.service.daily_cap import BANGKOK, DailyCap


def _usage(input_tokens, output_tokens, thinking=0):
    total = input_tokens + output_tokens + thinking
    return {"input_tokens": input_tokens, "output_tokens": output_tokens, "total_tokens": total}


class FakeGemini(BaseChatModel):
    """ตอบตามที่ตั้งไว้ และนับว่าถูกเรียกกี่ครั้ง (_astream = คำตอบ, _agenerate = เขียนคำถามใหม่)"""

    calls: list = []
    answer_finish: str = "STOP"
    rewrite_text: str = "FOLLOW_UP: คำถามที่เขียนใหม่"
    rewrite_finish: str = "STOP"
    answer_error: Exception | None = None

    @property
    def _llm_type(self):
        return "fake-gemini"

    def _generate(self, *args, **kwargs):
        raise NotImplementedError

    async def _agenerate(self, messages, stop=None, run_manager=None, **kwargs):
        self.calls.append("rewrite")
        message = AIMessage(content=self.rewrite_text, usage_metadata=_usage(300, 20, thinking=5))
        info = {"finish_reason": self.rewrite_finish}
        return ChatResult(generations=[ChatGeneration(message=message, generation_info=info)])

    async def _astream(self, messages, stop=None, run_manager=None, **kwargs):
        self.calls.append("answer")
        if self.answer_error:
            raise self.answer_error
        # Gemini ส่ง input มาใน chunk แรก ส่วน output เป็นส่วนเพิ่มของแต่ละ chunk
        yield ChatGenerationChunk(
            message=AIMessageChunk(content="สวัสดี", usage_metadata=_usage(100, 3))
        )
        yield ChatGenerationChunk(
            message=AIMessageChunk(content="ค่ะ", usage_metadata=_usage(0, 4)),
            generation_info={"finish_reason": self.answer_finish},
        )


class FakeEmbedding:
    def __init__(self):
        self.queries = []

    def embed_batch(self, texts):
        self.queries.append(texts)
        return [[0.0]] * len(texts)


class FakeStore:
    async def search(self, **kwargs):
        return []


@pytest.fixture
def gemini(monkeypatch):
    fake = FakeGemini(calls=[])
    monkeypatch.setattr(chat_service, "ChatGoogleGenerativeAI", lambda **kwargs: fake)
    return fake


def new_service():
    return ChatService(vector_store=FakeStore(), embedding=FakeEmbedding())


def ask(service, message="มีหูฟังไหม", session_id="s1"):
    async def collect():
        return [c async for c in service.chat(ChatRequest(message=message, session_id=session_id))]

    return asyncio.run(collect())


def text_of(chunks):
    return "".join(c.text_content for c in chunks if c.event_type == "chunk")


# --- เพดานรวมต่อวัน ---


def test_daily_cap_stops_gemini_calls_for_everyone(gemini, monkeypatch):
    monkeypatch.setattr(settings, "CHAT_DAILY_TOTAL_LIMIT", 2)
    service = new_service()

    ask(service, session_id="a")
    ask(service, session_id="b")
    assert gemini.calls == ["answer", "answer"]

    chunks = ask(service, session_id="c")  # คนใหม่ session ใหม่ ก็ต้องโดน
    assert gemini.calls == ["answer", "answer"]
    assert text_of(chunks) == DAILY_CAP_MESSAGE
    assert [c.event_type for c in chunks] == ["chunk", "done"]
    assert "c" not in service._history


def test_daily_cap_zero_turns_gemini_off(gemini, monkeypatch):
    monkeypatch.setattr(settings, "CHAT_DAILY_TOTAL_LIMIT", 0)
    assert text_of(ask(new_service())) == DAILY_CAP_MESSAGE
    assert gemini.calls == []


def test_daily_cap_resets_at_bangkok_midnight():
    now = datetime(2026, 12, 21, 23, 59, tzinfo=BANGKOK)
    cap = DailyCap(1, now=lambda: now)
    assert cap.try_acquire()
    assert not cap.try_acquire()

    now = datetime(2026, 12, 22, 0, 0, tzinfo=BANGKOK)
    assert cap.try_acquire()
    assert not cap.try_acquire()


# --- โควตาของ Google เต็มก่อนเพดานของเรา ---


def test_gemini_quota_is_explained_not_shown_as_an_error(gemini):
    gemini.answer_error = ResourceExhausted("quota")
    service = new_service()
    chunks = ask(service)
    assert [c.event_type for c in chunks] == ["chunk", "done"]
    assert text_of(chunks) == QUOTA_MESSAGE
    assert service._history["s1"].messages == []


def test_other_gemini_failures_are_still_errors(gemini):
    gemini.answer_error = ServiceUnavailable("down")
    assert "error" in [c.event_type for c in ask(new_service())]


# --- ความยาวข้อมูลเข้า ---


def test_message_length_counts_characters_not_bytes(gemini, monkeypatch):
    monkeypatch.setattr(settings, "CHAT_MAX_MESSAGE_CHARS", 10)
    service = new_service()

    assert text_of(ask(service, message="สวัสดีครับ")) == "สวัสดีค่ะ"  # 10 ตัวอักษร = 30 byte
    assert gemini.calls == ["answer"]

    chunks = ask(service, message="สวัสดีครับบ")
    assert [c.event_type for c in chunks] == ["error", "done"]
    assert "10" in chunks[0].text_content
    assert gemini.calls == ["answer"]


def test_long_session_id_is_rejected_and_not_stored(gemini, monkeypatch):
    monkeypatch.setattr(settings, "CHAT_MAX_SESSION_ID_CHARS", 5)
    service = new_service()
    chunks = ask(service, session_id="123456")
    assert [c.event_type for c in chunks] == ["error", "done"]
    assert gemini.calls == []
    assert not service._history


# --- เพดาน output token ---


def test_both_real_clients_send_the_output_limit(monkeypatch):
    # ใช้ client จริง (ไม่ยิงเน็ต) เพื่อจับกรณีพิมพ์ชื่อ parameter ผิดแล้ว library เมินเงียบๆ
    monkeypatch.setattr(settings, "GOOGLE_API_KEY", "test-key")
    monkeypatch.setattr(settings, "CHAT_ANSWER_MAX_TOKENS", 111)
    monkeypatch.setattr(settings, "CHAT_REWRITE_MAX_TOKENS", 22)
    service = new_service()
    assert isinstance(service._llm, ChatGoogleGenerativeAI)
    assert service._llm._prepare_params(stop=None).max_output_tokens == 111
    assert service._rewriter_llm._prepare_params(stop=None).max_output_tokens == 22


def test_truncated_answer_tells_the_user_but_stays_out_of_history(gemini):
    gemini.answer_finish = "MAX_TOKENS"
    service = new_service()
    text = text_of(ask(service))
    assert text.startswith("สวัสดีค่ะ")
    assert TRUNCATED_NOTICE in text
    assert service._history["s1"].messages[-1].content == "สวัสดีค่ะ"


def test_complete_answer_has_no_notice(gemini):
    assert text_of(ask(new_service())) == "สวัสดีค่ะ"


@pytest.mark.parametrize(
    ("finish", "expected"),
    [("STOP", ["คำถามที่เขียนใหม่", "แล้วสีอื่นล่ะ"]), ("MAX_TOKENS", ["แล้วสีอื่นล่ะ"])],
)
def test_truncated_rewrite_falls_back_to_the_question(gemini, finish, expected):
    gemini.rewrite_finish = finish
    service = new_service()
    ask(service)
    ask(service, message="แล้วสีอื่นล่ะ")
    assert gemini.calls == ["answer", "rewrite", "answer"]
    assert service._embedding.queries[-1] == expected


# --- log การใช้ token ---


def test_logs_tokens_of_every_gemini_call(gemini, caplog):
    service = new_service()
    ask(service)
    with caplog.at_level(logging.INFO):
        ask(service, message="แล้วสีอื่นล่ะ")
    usage = [r.getMessage() for r in caplog.records if "Gemini usage" in r.getMessage()]
    assert len(usage) == 2
    assert "call=rewrite" in usage[0] and "input=300 output=20 thinking=5" in usage[0]
    assert "call=answer" in usage[1] and "input=100 output=7 thinking=0" in usage[1]


def test_logs_tokens_when_the_user_leaves_midway(gemini, caplog):
    async def leave_after_first_chunk(service):
        stream = service.chat(ChatRequest(message="มีหูฟังไหม", session_id="s1"))
        await stream.__anext__()
        await stream.aclose()

    with caplog.at_level(logging.INFO):
        asyncio.run(leave_after_first_chunk(new_service()))
    assert any("call=answer" in r.getMessage() for r in caplog.records)


# --- ค่าตั้ง ---


@pytest.mark.parametrize("name", ["CHAT_MAX_MESSAGE_CHARS", "CHAT_ANSWER_MAX_TOKENS"])
def test_settings_reject_values_that_would_remove_a_limit(name):
    with pytest.raises(ValueError):
        Settings(**{name: 0})
