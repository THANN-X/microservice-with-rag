"""Chat service — RAG business logic using LangChain."""

import asyncio
import logging
import re
import time
from collections import OrderedDict
from dataclasses import dataclass, field, replace
from typing import AsyncGenerator, AsyncIterator, TypeVar

from google.api_core.exceptions import ResourceExhausted
from langchain_core.messages import AIMessage, BaseMessage, HumanMessage
from langchain_core.prompts import ChatPromptTemplate, MessagesPlaceholder
from langchain_google_genai import ChatGoogleGenerativeAI

from app.config import settings
from app.core.domain.models import (
    ChatRequest,
    ChatResponseChunk,
    ProductResult,
)
from app.core.port.embedding_port import EmbeddingPort
from app.core.port.vector_store_port import VectorStorePort
from app.core.service.daily_cap import DailyCap

logger = logging.getLogger(__name__)

T = TypeVar("T")

SYSTEM_TEMPLATE = (
    "คุณเป็นผู้ช่วย AI ของร้านค้าออนไลน์ 'อนันตา' "
    "ตอบคำถามเกี่ยวกับสินค้าโดยอ้างอิงจากข้อมูลสินค้าที่ให้มาเท่านั้น "
    "ถ้าไม่มีข้อมูลสินค้าที่เกี่ยวข้อง หรือสินค้าที่ให้มาไม่ตรงกับที่ผู้ใช้ต้องการเลย ให้บอกอย่างสุภาพว่าไม่พบสินค้า และ **ห้าม** เสนอชื่อสินค้าที่ไม่เกี่ยวข้องเด็ดขาด "
    "ตัวเลือกที่กำกับว่าสินค้าหมด ให้บอกผู้ใช้ตามจริงว่าหมด และ **ห้าม** แนะนำให้ซื้อ "
    "ตอบเป็นภาษาไทย สุภาพ กระชับ และเป็นมิตร\n\n"
    "--- ข้อมูลสินค้าจากระบบ ---\n{context}"
)


# prompt ตัวเดิมเป็นตัวอย่างมาตรฐานของ LangChain ซึ่งไม่ได้พูดถึงการเปลี่ยนหัวข้อเลย
# ผลคือพอผู้ใช้ถามมือถือแล้วสลับไปถามเสื้อผ้า มันเขียนคำถามใหม่เป็น
# "มีสมาร์ทโฟนสีเขียวไม่เกิน 50,000 หรือทางร้านมีเสื้อผ้าด้วยหรือไม่" แล้วค้นได้แต่มือถือ
# กฎข้อ NEW กับตัวอย่างที่ถามเรื่องใหม่มีไว้กันเคสนี้โดยเฉพาะ
#
# เกณฑ์ต้องเป็น "คำถามบอกไหมว่าถามถึงสินค้าอะไร" ไม่ใช่ "อ่านรู้เรื่องด้วยตัวเองไหม" แบบที่เคยใช้
# เพราะ "รุ่นไหนถูกที่สุด" เป็นประโยคสมบูรณ์ โมเดลจึงคืนมาทั้งอย่างนั้น หัวข้อหูฟังจากเทิร์นก่อนหาย
# แล้วค้นได้แต่มือถือ จนตอบผู้ใช้ว่าร้านไม่มีหูฟัง
#
# ให้โมเดลบอกออกมาตรงๆ ว่า NEW หรือ FOLLOW_UP เพราะเดาจาก "ข้อความถูกแก้ไหม" ไม่ได้
# ต่อให้สั่งให้คืนคำถามเดิมเป๊ะ มันก็ยังเกลา "แล้วกาต้มน้ำล่ะ มีไหม" เป็น "มีกาต้มน้ำไหม"
CONTEXTUALIZE_TEMPLATE = (
    "You prepare the user's latest question for searching an online store's product catalog. "
    "Decide whether it needs the chat history, then answer in one of two forms:\n"
    "NEW\n"
    "FOLLOW_UP: <standalone question>\n\n"
    "NEW: the latest question itself names a product or product category, or asks about the "
    "store in general. It is searched exactly as the user typed it, so output only the word NEW.\n"
    "FOLLOW_UP: the latest question does not say which product it is about (it only says "
    "'which one', 'the cheapest', another colour, a brand or a budget), or it points back to a "
    "product already shown ('this one', 'the second one'). A question can be a complete "
    "sentence and still not say which product it is about.\n\n"
    "Rules for the standalone question:\n"
    "1. Always name the product type from the previous turn, or the exact product the user "
    "points back to.\n"
    "2. Keep an earlier constraint (colour, budget, brand) only if the latest question does "
    "not replace it.\n"
    "3. One short question in the user's language. No answer, no explanation.\n\n"
    "Examples:\n"
    "History: the user asked for green phones under 50,000 baht.\n"
    "Latest: 'ร้านมีเสื้อผ้าขายไหม' -> NEW\n"
    "History: the user asked about noise-cancelling headphones.\n"
    "Latest: 'แล้วสีอื่นมีไหม' -> FOLLOW_UP: หูฟังตัดเสียงรบกวนมีสีอื่นไหม\n"
    "History: the user asked about electric kettles.\n"
    "Latest: 'อันไหนถูกสุด' -> FOLLOW_UP: กาต้มน้ำไฟฟ้าอันไหนถูกสุด\n"
    "Latest: 'แล้วรองเท้าล่ะ อันไหนถูกสุด' -> NEW"
)

FOLLOW_UP_PREFIX = "FOLLOW_UP:"

# ส่งเข้าตัวเขียน query ใหม่แค่ 3 เทิร์นล่าสุด คำตอบเก่าๆ ที่ยาวและเต็มไปด้วยชื่อสินค้า
# ดึงคำถามใหม่ให้เอนไปหาหมวดเดิม ส่วน chain ที่ตอบผู้ใช้ยังเห็นประวัติเต็มตามเดิม
REWRITE_HISTORY_MSGS = 6

# markdown กับช่องว่างที่ Gemini แทรกกลางชื่อสินค้า ต้องตัดออกก่อนเทียบชื่อ
_MARKUP = re.compile(r"[*_`#~\s]+")

# token ที่สั้นกว่านี้ในชื่อสินค้า ("5", "XL") ต้องเจอแบบติดกับ token ข้างเคียง ไม่ใช่โผล่ที่ไหนก็ได้
MIN_STANDALONE_TOKEN_LEN = 3


DAILY_CAP_MESSAGE = (
    "ขออภัยค่ะ วันนี้มีผู้ใช้ผู้ช่วย AI ครบจำนวนที่เปิดให้ทดลองใช้แล้ว "
    "กลับมาถามใหม่ได้หลังเที่ยงคืนนะคะ ระหว่างนี้ยังค้นหาและสั่งซื้อสินค้าในร้านได้ตามปกติค่ะ"
)
# Google ตอบ 429 ทั้งตอนเต็มต่อนาทีและเต็มต่อวัน จึงบอกผู้ใช้ให้ครอบคลุมทั้งสองกรณี
QUOTA_MESSAGE = (
    "ขออภัยค่ะ ตอนนี้มีคนใช้ผู้ช่วย AI พร้อมกันหลายคน รอสักครู่แล้วลองใหม่นะคะ "
    "ถ้ายังไม่ได้ แสดงว่าโควตาทดลองของวันนี้หมดแล้ว กลับมาใหม่พรุ่งนี้ได้เลยค่ะ"
)
TRUNCATED_NOTICE = "คำตอบยาวเกินกำหนดจึงแสดงได้ไม่ครบ ลองถามให้เจาะจงขึ้น หรือถามทีละเรื่องนะคะ"

# ปิด retry ของ google-api-core ซึ่งเป็นค่าเริ่มต้นที่ซ่อนอยู่ใต้ LangChain
# เจอ 503 แล้วมันยิงซ้ำเงียบๆ (log แค่ระดับ DEBUG) ได้นาน 10 นาที แชทจึงค้างและโควตาต่อนาทีหมดไปด้วย
# max_retries กับ timeout ของ ChatGoogleGenerativeAI แก้ไม่ได้ เพราะรุ่น 2.0.7 ไม่ได้เอาไปใช้กับโมเดลแชท
# ที่เหลือคือ retry ของ LangChain ซึ่งยิงรวมไม่เกิน 2 ครั้งและ log WARNING ก่อนยิงซ้ำ
NO_HIDDEN_RETRY = {"retry": None}


async def _with_idle_timeout(stream: AsyncIterator[T], seconds: float) -> AsyncIterator[T]:
    """ส่งต่อทุกชิ้นจาก stream แต่โยน TimeoutError ถ้าต้องรอชิ้นถัดไป (รวมชิ้นแรก) นานเกินกำหนด"""
    while True:
        try:
            async with asyncio.timeout(seconds):
                item = await stream.__anext__()
        except StopAsyncIteration:
            return
        except TimeoutError as e:
            raise TimeoutError(f"Gemini sent nothing for {seconds:g}s") from e
        yield item


@dataclass
class _GeminiUsage:
    """รวม token ของการเรียก Gemini หนึ่งครั้ง ตอน stream ตัวเลขมาเป็นส่วนเพิ่มของแต่ละ chunk"""

    call: str
    input_tokens: int = 0
    output_tokens: int = 0
    total_tokens: int = 0
    finish_reason: str = ""

    def add(self, message: BaseMessage) -> None:
        usage = getattr(message, "usage_metadata", None) or {}
        self.input_tokens += usage.get("input_tokens", 0)
        self.output_tokens += usage.get("output_tokens", 0)
        self.total_tokens += usage.get("total_tokens", 0)
        self.finish_reason = message.response_metadata.get("finish_reason") or self.finish_reason

    @property
    def truncated(self) -> bool:
        return self.finish_reason == "MAX_TOKENS"

    def log(self) -> None:
        if not self.total_tokens:
            logger.warning("Gemini usage call=%s not reported", self.call)
            return
        # langchain-google-genai 2.0.7 ไม่ส่ง token ที่ใช้คิดมาให้ แต่ยอดรวมนับไว้ด้วย จึงหาได้จากส่วนต่าง
        # Google คิดเงิน thinking ในราคา output
        thinking = max(0, self.total_tokens - self.input_tokens - self.output_tokens)
        logger.info(
            "Gemini usage call=%s model=%s input=%d output=%d thinking=%d finish=%s",
            self.call,
            settings.GEMINI_MODEL,
            self.input_tokens,
            self.output_tokens,
            thinking,
            self.finish_reason or "-",
        )


@dataclass
class _Session:
    """ประวัติของ session หนึ่ง พร้อมเวลาที่ถูกใช้ล่าสุดไว้ให้ตัวกวาดใช้ตัดสิน"""

    messages: list = field(default_factory=list)
    # สินค้าที่ AI พูดถึงในคำตอบล่าสุด ใช้เป็น context ต่อเมื่อเทิร์นถัดไปถามต่อเรื่องเดิม
    last_products: list[ProductResult] = field(default_factory=list)
    last_active: float = 0.0


class ChatService:
    def __init__(
        self,
        vector_store: VectorStorePort,
        embedding: EmbeddingPort,
    ):
        self._vector_store = vector_store
        self._embedding = embedding
        self._daily_cap = DailyCap(settings.CHAT_DAILY_TOTAL_LIMIT)

        # LangChain LLM
        self._llm = ChatGoogleGenerativeAI(
            model=settings.GEMINI_MODEL,
            google_api_key=settings.GOOGLE_API_KEY,
            temperature=0.7,
            max_output_tokens=settings.CHAT_ANSWER_MAX_TOKENS,
        )

        # ตัวเขียน query ใหม่ต้องนิ่ง ใช้ LLM ตัวเดียวกับที่ตอบคำถาม (temperature 0.7) ไม่ได้
        # เพราะคำถามเดิมจะได้ query คนละแบบทุกครั้ง จนรอบแรกค้นไม่เจอ รอบสองเจอ โดยไม่มีอะไรเปลี่ยน
        self._rewriter_llm = ChatGoogleGenerativeAI(
            model=settings.GEMINI_MODEL,
            google_api_key=settings.GOOGLE_API_KEY,
            temperature=0.0,
            max_output_tokens=settings.CHAT_REWRITE_MAX_TOKENS,
        )

        # Prompt with conversation history
        self._prompt = ChatPromptTemplate.from_messages(
            [
                ("system", SYSTEM_TEMPLATE),
                MessagesPlaceholder(variable_name="chat_history"),
                ("human", "{question}"),
            ]
        )

        # RAG chain: prompt -> LLM -> parse output
        self._chain = self._prompt | self._llm.bind(**NO_HIDDEN_RETRY)

        # Contextualize query prompt
        self._contextualize_prompt = ChatPromptTemplate.from_messages(
            [
                ("system", CONTEXTUALIZE_TEMPLATE),
                MessagesPlaceholder(variable_name="chat_history"),
                ("human", "{question}"),
            ]
        )
        self._contextualize_chain = self._contextualize_prompt | self._rewriter_llm.bind(
            **NO_HIDDEN_RETRY
        )

        # In-memory conversation history per session (เรียงจากตัวที่ไม่ได้ใช้นานสุด -> ตัวล่าสุด)
        self._history: OrderedDict[str, _Session] = OrderedDict()

    def _session_history(self, session_id: str) -> list:
        """คืน list ประวัติของ session พร้อมกวาดตัวที่หมดอายุและคุมจำนวน session ไม่ให้โตไม่หยุด

        session_id มาจาก client ตรงๆ ถ้าเก็บทุกตัวไว้ตลอดอายุ process แรมจะโตทางเดียวจนโดน OOM kill
        (ยิง session_id สุ่มรัวๆ ก็เร่งให้ถึงจุดนั้นได้)
        """
        now = time.monotonic()
        self._purge_expired(now)

        session = self._history.get(session_id)
        if session is None:
            session = _Session()
            self._history[session_id] = session
        session.last_active = now
        self._history.move_to_end(session_id)

        # ตัวที่เพิ่งถูกแตะย้ายไปอยู่ท้ายสุดแล้ว จึงไม่มีทางโดนไล่ออกเอง
        while len(self._history) > settings.CONVERSATION_MAX_SESSIONS:
            evicted, _ = self._history.popitem(last=False)
            logger.info("Evicted least-recently-used chat session %s", evicted)

        return session.messages

    def _purge_expired(self, now: float) -> None:
        ttl = settings.CONVERSATION_TTL_SECONDS
        while self._history:
            # เรียงตามการใช้งานอยู่แล้ว เจอตัวแรกที่ยังไม่หมดอายุก็หยุดได้เลย
            session_id, session = next(iter(self._history.items()))
            if now - session.last_active < ttl:
                break
            del self._history[session_id]
            logger.info("Expired idle chat session %s (idle > %ds)", session_id, ttl)

    @staticmethod
    def _input_error(request: ChatRequest) -> str | None:
        if len(request.message) > settings.CHAT_MAX_MESSAGE_CHARS:
            return f"ข้อความยาวเกินไปค่ะ พิมพ์ได้ไม่เกิน {settings.CHAT_MAX_MESSAGE_CHARS} ตัวอักษรนะคะ"
        if len(request.session_id) > settings.CHAT_MAX_SESSION_ID_CHARS:
            return "รหัสการสนทนาไม่ถูกต้องค่ะ กรุณาเปิดหน้าแชทใหม่อีกครั้งนะคะ"
        return None

    async def _rewrite_query(self, message: str, chat_history: list) -> tuple[str, bool]:
        """คืน (คำที่ใช้ค้น, ต้องพกสินค้าของเทิร์นก่อนไปด้วยไหม)"""
        async with asyncio.timeout(settings.CHAT_REWRITE_TIMEOUT_SECONDS):
            response = await self._contextualize_chain.ainvoke(
                {"chat_history": chat_history[-REWRITE_HISTORY_MSGS:], "question": message}
            )
        usage = _GeminiUsage("rewrite")
        usage.add(response)
        usage.log()

        # query ที่ถูกตัดกลางประโยคอาจเหลือแต่เงื่อนไขครึ่งเดียว ค้นด้วยคำถามเดิมดีกว่า
        # และถือว่าไม่รู้ว่าถามต่อหรือเปล่า เหมือนตอนเรียกไม่สำเร็จใน chat()
        if usage.truncated:
            return message, True
        return self._parse_rewrite(response.content, message)

    async def chat(self, request: ChatRequest) -> AsyncGenerator[ChatResponseChunk, None]:
        # ด่านก่อนเสียเงิน: ต้องอยู่ก่อนทุกการเรียก Gemini และก่อนสร้าง session ในหน่วยความจำ
        if error := self._input_error(request):
            yield ChatResponseChunk(event_type="error", text_content=error)
            yield ChatResponseChunk(event_type="done")
            return

        if not self._daily_cap.try_acquire():
            logger.warning("Daily chat cap reached (%d questions)", settings.CHAT_DAILY_TOTAL_LIMIT)
            # ส่งเป็น chunk ไม่ใช่ error เพราะระบบไม่ได้พัง หน้าเว็บจะแสดงเป็นข้อความปกติของผู้ช่วย
            yield ChatResponseChunk(event_type="chunk", text_content=DAILY_CAP_MESSAGE)
            yield ChatResponseChunk(event_type="done")
            return
        logger.info(
            "Chat question %d/%d today", self._daily_cap.used, settings.CHAT_DAILY_TOTAL_LIMIT
        )

        # 0. Contextualize user query using chat history
        chat_history = self._session_history(request.session_id)
        session = self._history[request.session_id]
        search_query = request.message
        keep_previous = False

        if chat_history:
            try:
                search_query, keep_previous = await self._rewrite_query(
                    request.message, chat_history
                )
                logger.info(
                    "Contextualized query (keep_previous=%s): %s", keep_previous, search_query
                )
            except Exception:
                logger.exception("Error contextualizing query")
                # ไม่รู้ว่าถามต่อเรื่องเดิมหรือเปลี่ยนเรื่อง จึงพกสินค้าเดิมไปด้วย
                # ไม่งั้น "รุ่นไหนถูกที่สุด" จะค้นได้แต่ของหมวดอื่น แล้วตอบว่าร้านไม่มีของที่เพิ่งแนะนำ
                # ถ้าที่จริงเปลี่ยนเรื่อง ผลค้นหาของเรื่องใหม่ก็ยังอยู่ครบ แค่มีของเก่าต่อท้าย
                keep_previous = True

        # 1-3. Embed the query (or queries), retrieve products, build RAG context
        # แยก try ของตัวเองเพราะค้นหาล่มคนละสาเหตุกับ LLM ล่ม และควรมีข้อความแจ้งของตัวเอง
        # ตกลงไปตอบด้วย context ว่างไม่ได้ เพราะ system prompt จะสั่งให้ตอบว่า "ไม่พบสินค้า"
        # เท่ากับบอกผู้ใช้เต็มปากว่าร้านไม่มีของ ทั้งที่แค่ Qdrant ล่มชั่วคราว
        try:
            products: list[ProductResult] = await self._retrieve(request.message, search_query)
            if keep_previous:
                products = await self._with_previous(products, session.last_products)
            context = self._build_context(products)
        except Exception:
            logger.exception("Error retrieving products")
            yield ChatResponseChunk(
                event_type="error",
                text_content="ขออภัยค่ะ ระบบค้นหาสินค้าขัดข้องชั่วคราว กรุณาลองใหม่อีกครั้งนะคะ",
            )
            yield ChatResponseChunk(event_type="done")
            return

        reply_content = ""
        failed = False
        usage = _GeminiUsage("answer")

        # 5. Invoke LangChain chain
        try:
            stream = self._chain.astream(
                {
                    "context": context,
                    "chat_history": chat_history,
                    "question": request.message,
                }
            )
            async for chunk in _with_idle_timeout(
                stream, settings.CHAT_ANSWER_IDLE_TIMEOUT_SECONDS
            ):
                usage.add(chunk)
                if chunk.content:
                    reply_content += chunk.content
                    yield ChatResponseChunk(event_type="chunk", text_content=chunk.content)

            # ชน CHAT_ANSWER_MAX_TOKENS: บอกผู้ใช้ตรงๆ ว่าคำตอบไม่ครบ ดีกว่าปล่อยให้จบกลางประโยคเฉยๆ
            # ไม่ใส่ใน reply_content เพื่อไม่ให้ข้อความของระบบปนเข้าประวัติที่ส่งกลับให้โมเดล
            if usage.truncated:
                separator = "\n\n" if reply_content else ""
                yield ChatResponseChunk(
                    event_type="chunk", text_content=f"{separator}*({TRUNCATED_NOTICE})*"
                )

            # 5.1 Yield products that were actually mentioned by the AI
            relevant_product_ids = self._mentioned_product_ids(products, reply_content)

            if relevant_product_ids:
                yield ChatResponseChunk(event_type="products", product_ids=relevant_product_ids)

            yield ChatResponseChunk(event_type="done")
        except ResourceExhausted:
            # โควตารวมของโปรเจกต์เต็ม ไม่ใช่ระบบพัง จึงตอบเป็นข้อความปกติเหมือนตอนชนเพดานของเราเอง
            failed = True
            logger.warning("Gemini quota exhausted")
            separator = "\n\n" if reply_content else ""
            yield ChatResponseChunk(event_type="chunk", text_content=separator + QUOTA_MESSAGE)
            yield ChatResponseChunk(event_type="done")
        except Exception:
            failed = True
            logger.exception("LangChain chain error")

            # Yield any products mentioned before the crash
            relevant_product_ids = self._mentioned_product_ids(products, reply_content)
            if relevant_product_ids:
                yield ChatResponseChunk(event_type="products", product_ids=relevant_product_ids)

            yield ChatResponseChunk(
                event_type="error", text_content="ขออภัยค่ะ ระบบ AI มีปัญหาชั่วคราว กรุณาลองใหม่อีกครั้งนะคะ"
            )
        finally:
            # อยู่ใน finally เพราะผู้ใช้ปิดแท็บกลางคันก็ยังเสียค่า token ที่สร้างไปแล้ว
            usage.log()

            # 6. Update conversation history
            # ต้องอยู่ใน finally เพราะถ้าผู้ใช้ปิดแท็บกลางคัน generator จะถูกปิดที่บรรทัด yield
            # โค้ดที่อยู่ถัดจาก try จะไม่ถูกรันเลย เทิร์นนั้นหายไปจากประวัติทั้งที่ผู้ใช้เห็นคำตอบไปแล้ว
            # แต่ไม่บันทึกเมื่อ error หรือคำตอบว่าง — ข้อความพังจะถูกส่งกลับเข้าโมเดลในเทิร์นถัดไป
            # ส่วนคำตอบที่ขาดเพราะผู้ใช้ปิดแท็บยังบันทึก เพราะเป็นสิ่งที่ผู้ใช้เห็นจริงและใช้อ้างอิงต่อได้
            if not failed and reply_content.strip():
                chat_history.append(HumanMessage(content=request.message))
                chat_history.append(AIMessage(content=reply_content))

                mentioned = set(self._mentioned_product_ids(products, reply_content))
                if mentioned:
                    session.last_products = [p for p in products if p.product_id in mentioned]
                elif not keep_previous:
                    # เปลี่ยนเรื่องแล้วไม่เจอสินค้า ถ้าไม่ล้าง เทิร์นถัดไปจะได้ของเรื่องเก่ากลับมา
                    session.last_products = []

                # Trim history to prevent token overflow
                # ตัดในที่ เพื่อให้ยังเป็น list เดียวกับที่ _Session ถืออยู่
                max_msgs = settings.CONVERSATION_MAX_HISTORY * 2
                if len(chat_history) > max_msgs:
                    del chat_history[:-max_msgs]

    @staticmethod
    def _parse_rewrite(output: str, message: str) -> tuple[str, bool]:
        """แปลงคำตอบของตัวเขียนคำถามใหม่เป็น (คำที่ใช้ค้น, เป็นคำถามต่อเนื่องไหม)

        อะไรที่ไม่ใช่ FOLLOW_UP ใช้คำถามที่ผู้ใช้พิมพ์ทั้งหมด รวมถึงกรณีที่โมเดลตอบผิดรูปแบบ
        เพราะข้อความที่ไม่รู้ว่าคืออะไรไม่ควรถูกเอาไปค้นหรือดึงสินค้าของเรื่องเดิมกลับมา
        """
        output = output.strip()
        if output.startswith(FOLLOW_UP_PREFIX):
            query = output.removeprefix(FOLLOW_UP_PREFIX).strip()
            return query or message, True
        if output != "NEW":
            logger.warning("Unexpected rewriter output: %r", output[:200])
        return message, False

    async def _retrieve(self, raw_query: str, search_query: str) -> list[ProductResult]:
        """ค้นด้วยคำถามที่เขียนใหม่ และค้นด้วยคำถามดิบที่ผู้ใช้พิมพ์ควบคู่กันไป

        ต่อให้ตัวเขียนคำถามใหม่ลากเงื่อนไขเทิร์นก่อนมาปนอีก สินค้าที่ตรงกับสิ่งที่ผู้ใช้
        พิมพ์จริงก็ยังเข้า context ต้นทุนคือ embed เพิ่มหนึ่งคำถาม ซึ่งรวมอยู่ใน batch เดียวกันอยู่แล้ว
        """
        queries = [search_query]
        if raw_query.strip() and raw_query.strip() != search_query.strip():
            queries.append(raw_query)

        # embed เป็นงาน CPU ล้วนและเป็น sync เรียกตรงๆ จะบล็อก event loop ทั้ง process
        # (ทุก gRPC stream, health check และงาน index จาก Kafka อยู่บน loop เดียวกันหมด)
        # ยิงทุกคำถามเป็น batch เดียวใน thread แยก ได้ทั้งไม่บล็อกและเหลือ forward pass เดียว
        embeddings = await asyncio.to_thread(self._embedding.embed_batch, queries)

        ranked_lists: list[list[ProductResult]] = list(
            await asyncio.gather(
                *(
                    self._vector_store.search(
                        query_embedding=embedding,
                        top_k=settings.RAG_TOP_K,
                        score_threshold=settings.RAG_SCORE_THRESHOLD,
                    )
                    for embedding in embeddings
                )
            )
        )
        for query, hits in zip(queries, ranked_lists):
            logger.info("Retrieved %d for %r: %s", len(hits), query, self._format_hits(hits))

        ranked_lists = [self._drop_inactive(hits) for hits in ranked_lists]
        products = self._merge_ranked(ranked_lists, settings.RAG_TOP_K)
        if len(ranked_lists) > 1:
            logger.info("Merged context: %s", self._format_hits(products))
        return products

    @staticmethod
    def _drop_inactive(products: list[ProductResult]) -> list[ProductResult]:
        """ตัดตัวเลือกที่ปิดขายออก สินค้าที่ปิดครบทุกตัวเลือกก็ตัดทั้งชิ้น การ์ดสินค้าจึงไม่ขึ้นด้วย

        ไม่มีคีย์ is_active (point ที่เขียนก่อนมีช่องนี้) ถือว่ายังขาย เหมือน get_product ของ vector store
        เพราะ variant ทุกตัวเริ่มต้นแบบเปิดขาย ถ้าเดาว่าปิด สินค้าเก่าทั้งหมดจะหายจากแชท
        """
        kept = []
        for p in products:
            active = [v for v in p.variants or [] if v.get("is_active") is not False]
            if active or not p.variants:
                kept.append(replace(p, variants=active))
        return kept

    @staticmethod
    def _merge_ranked(ranked_lists: list[list[ProductResult]], limit: int) -> list[ProductResult]:
        """สลับหยิบทีละอันดับจากทุกรายการ เพื่อให้ทุกคำถามมีที่ใน context เสมอ

        เรียงตามคะแนนล้วนไม่ได้ — คำถามที่ปนเปื้อนมักได้คะแนนสูงกว่าเพราะคำเยอะกว่าและ
        ตรงกับสินค้าหมวดเดิมเป๊ะกว่า แล้วจะเบียดสินค้าที่ผู้ใช้ถามจริงตกไปทั้งหมด
        """
        merged: dict[int, ProductResult] = {}
        order: list[ProductResult] = []
        depth = max((len(lst) for lst in ranked_lists), default=0)
        for rank in range(depth):
            for lst in ranked_lists:
                if rank >= len(lst):
                    continue
                p = lst[rank]
                seen = merged.get(p.product_id)
                if seen is None:
                    merged[p.product_id] = p
                    order.append(p)
                elif p.relevance_score > seen.relevance_score:
                    seen.relevance_score = p.relevance_score
        return order[:limit]

    async def _with_previous(
        self, products: list[ProductResult], previous: list[ProductResult]
    ) -> list[ProductResult]:
        """ต่อท้ายด้วยสินค้าที่เพิ่งแนะนำไปในเทิร์นก่อน สำหรับคำถามอย่าง "รุ่นไหนถูกที่สุด"

        ผลค้นหาอย่างเดียวไม่พอ เพราะคำถามดิบที่ไม่มีชื่อสินค้าดึงของหมวดอื่นมาแย่งที่ไปเกือบครึ่ง
        รุ่นที่ถูกที่สุดจึงอาจตกไป และถ้าตัวเขียนคำถามใหม่ทำหัวข้อหาย ก็จะไม่เหลือสินค้าที่คุยกันอยู่เลย
        ตัวที่ค้นไม่เจอซ้ำต้องอ่านใหม่ เพราะที่จำไว้เป็นข้อมูลของเทิร์นก่อน ระหว่างนั้นอาจปิดขายหรือหมดไปแล้ว
        (ของที่ปิดขายไม่อยู่ในผลค้นหาแน่ๆ ถ้าใช้ที่จำไว้เลย มันจะกลับมาทุกครั้ง)
        """
        found = {p.product_id for p in products}
        ids = [p.product_id for p in previous if p.product_id not in found][: settings.RAG_TOP_K]
        if not ids:
            return products

        current = self._drop_inactive(await self._vector_store.get_products(ids))
        carried = sorted(current, key=lambda p: ids.index(p.product_id))
        logger.info("Carried over from previous turn: %s", self._format_hits(carried))
        return products + carried

    @staticmethod
    def _mentioned_product_ids(products: list[ProductResult], reply: str) -> list[int]:
        """หาว่า AI พูดถึงสินค้าชิ้นไหนบ้าง เพื่อส่ง id ให้หน้าเว็บแสดงการ์ดสินค้า

        เทียบชื่อเต็มแบบ substring ไม่ได้ผล เพราะ Gemini เรียบเรียงชื่อใหม่เป็นประจำ
        เช่นสินค้าชื่อ "ซีนิท หูฟังไร้สาย" ถูกเขียนในคำตอบว่า "**รุ่นซีนิท**"
        แล้วการ์ดหายทั้งข้อความทั้งที่ AI แนะนำสินค้าครบ
        จึงเช็คว่าทุกคำในชื่อสินค้าโผล่ในคำตอบครบหรือไม่ หลังตัด markdown และช่องว่างออก
        ถ้า AI ตอบว่าไม่พบสินค้า จะไม่มีชื่อแบรนด์ในคำตอบ ผลลัพธ์จึงว่างตามเดิม
        """
        haystack = _MARKUP.sub("", reply)
        ids: list[int] = []
        for p in products:
            tokens = [_MARKUP.sub("", t) for t in p.name.split()]
            tokens = [t for t in tokens if t]
            if tokens and ChatService._name_mentioned(tokens, haystack):
                ids.append(p.product_id)
        return ids

    @staticmethod
    def _name_mentioned(tokens: list[str], haystack: str) -> bool:
        """ทุก token ต้องโผล่ในคำตอบ และ token สั้นต้องโผล่แบบติดกับ token ข้างเคียงของชื่อนั้นจริงๆ

        haystack ถูกตัดช่องว่างออกหมดเพื่อให้ทนกับการที่ Gemini แทรก markdown กลางชื่อ
        ผลข้างเคียงคือ token สั้นแมตช์ข้ามขอบคำได้ง่ายมาก — สินค้า "ซีนิท หูฟัง รุ่น 5"
        จะเด้งการ์ดขึ้นมาทั้งที่ AI แนะนำ "รุ่น 3" ถ้าในคำตอบมีคำว่า "รับประกัน 5 ปี" อยู่ที่ไหนสักแห่ง
        การบังคับให้เจอ "รุ่น5" ติดกัน ตัดเคสนี้ทิ้งโดยไม่ทำให้ชื่อที่ถูกเรียบเรียงใหม่หลุดหาย
        """
        for i, token in enumerate(tokens):
            if token not in haystack:
                return False
            if len(token) >= MIN_STANDALONE_TOKEN_LEN:
                continue
            neighbours = []
            if i > 0:
                neighbours.append(tokens[i - 1] + token)
            if i + 1 < len(tokens):
                neighbours.append(token + tokens[i + 1])
            if neighbours and not any(n in haystack for n in neighbours):
                return False
        return True

    @staticmethod
    def _format_hits(products: list[ProductResult]) -> str:
        if not products:
            return "(ไม่มี)"
        return ", ".join(f"{p.name} {p.relevance_score:.4f}" for p in products)

    @staticmethod
    def _build_context(products: list[ProductResult]) -> str:
        if not products:
            return "ไม่พบสินค้าที่เกี่ยวข้องในระบบ"

        lines = ["สินค้าที่เกี่ยวข้อง:"]
        for i, p in enumerate(products, 1):
            # payload จาก Qdrant อาจมีคีย์อยู่แต่ค่าเป็น None (point ที่เขียนด้วยสคีมาเก่าหรือเครื่องมืออื่น)
            # ซึ่ง .get(k, default) ไม่ช่วย และ f"{None:.2f}" จะโยน TypeError ทำให้ทั้งเทิร์นตาย
            # stock ที่ไม่มีหรือเป็น None คือไม่รู้ จึงไม่บอกว่าหมด
            in_stock = [v for v in p.variants or [] if v.get("stock") is None or v["stock"] > 0]
            if p.variants and not in_stock:
                availability = "สินค้าหมดทุกตัวเลือก"
            else:
                # คิดจากตัวเลือกที่ซื้อได้ ไม่ใช้ p.min_price เพราะค่านั้นรวมตัวที่หมดและปิดขายไว้ด้วย
                prices = [v["price"] for v in in_stock if (v.get("price") or 0) > 0]
                start = min(prices, default=0.0) if p.variants else p.min_price or 0.0
                availability = f"ราคาเริ่มต้น {start:.2f} บาท"
            product_info = f"{i}. {p.name} — {p.description} ({availability})"

            # Format variants if available
            if p.variants:
                variant_lines = []
                for v in p.variants:
                    v_name = v.get("name") or ""
                    v_price = v.get("price") or 0.0
                    v_attrs = v.get("attributes") or {}
                    attr_str = ", ".join(f"{k}: {val}" for k, val in v_attrs.items())
                    sold_out = "" if v in in_stock else ", สินค้าหมด"
                    variant_info = f"    - ตัวเลือก: {v_name} (ราคา {v_price:.2f} บาท{sold_out})"
                    if attr_str:
                        variant_info += f" [{attr_str}]"
                    variant_lines.append(variant_info)
                product_info += "\n" + "\n".join(variant_lines)

            lines.append(product_info)

        return "\n".join(lines)
