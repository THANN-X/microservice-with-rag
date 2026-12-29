"""Qdrant vector store adapter — implements VectorStorePort."""

import logging

from qdrant_client import AsyncQdrantClient
from qdrant_client.models import (
    Distance,
    FieldCondition,
    Filter,
    MatchValue,
    PointStruct,
    VectorParams,
)

from app.config import settings
from app.core.domain.models import ProductDocument, ProductResult, VariantInfo
from app.core.port.vector_store_port import VectorStorePort

logger = logging.getLogger(__name__)


class CollectionDimensionError(RuntimeError):
    """ขนาดเวกเตอร์ของ collection ที่มีอยู่ไม่ตรงกับ EMBEDDING_DIM"""

    def __init__(self, collection: str, current: int, expected: int):
        super().__init__(
            f"Qdrant collection '{collection}' holds {current}-dimension vectors "
            f"but EMBEDDING_DIM={expected}. Nothing was deleted. "
            f"Either set EMBEDDING_DIM={current} (with the EMBEDDING_MODEL that built it), "
            "or, to switch models, set QDRANT_COLLECTION to a new name and re-index the products "
            "into it: Kafka will not send old product events again."
        )


class QdrantVectorStore(VectorStorePort):
    def __init__(self, client: AsyncQdrantClient):
        self._client = client
        self._collection = settings.QDRANT_COLLECTION

    async def ensure_collection(self) -> None:
        collections = await self._client.get_collections()
        names = [c.name for c in collections.collections]

        if self._collection in names:
            # WHY โยน error แทนการลบแล้วสร้างใหม่? Kafka commit offset ไปแล้ว ไม่ส่ง event เก่ามาเติมให้
            #     ตั้งค่าผิดครั้งเดียวสินค้าทั้งร้านจะหายจากแชท
            # WHY ไม่ครอบ try? อ่านขนาดไม่ได้ก็ไม่รู้ว่าใช้ได้ไหม ให้ start ไม่ขึ้นแล้ว restart ลองใหม่ดีกว่า
            info = await self._client.get_collection(self._collection)
            current_dim = getattr(info.config.params.vectors, "size", None)
            if current_dim is not None and current_dim != settings.EMBEDDING_DIM:
                raise CollectionDimensionError(
                    self._collection, current_dim, settings.EMBEDDING_DIM
                )
            return

        await self._client.create_collection(
            collection_name=self._collection,
            vectors_config=VectorParams(
                size=settings.EMBEDDING_DIM,
                distance=Distance.COSINE,
            ),
        )
        logger.info("Created Qdrant collection: %s", self._collection)

    async def upsert_product(self, product: ProductDocument, embedding: list[float]) -> None:
        payload = {
            "product_id": product.product_id,
            "name": product.name,
            "description": product.description,
            "categories": product.categories,
            "min_price": product.min_price(),
            # WHY ต้องเก็บครบทุก field ของ VariantInfo? consumer อ่าน payload นี้กลับมาแก้แล้วเขียนทับทุก event
            #     field ที่ไม่ได้เก็บจะถูกรีเซ็ตเป็นค่า default ทุกรอบ (เดิม is_active ของ variant หายแบบนี้)
            "variants": [
                {
                    "variant_id": v.variant_id,
                    "sku": v.sku,
                    "name": v.name,
                    "price": v.price,
                    "stock": v.stock,
                    "is_active": v.is_active,
                    "attributes": v.attributes,
                    "updated_at": v.updated_at,
                }
                for v in product.variants
            ],
            "is_active": product.is_active,
            "updated_at": product.updated_at,
        }
        point = PointStruct(
            id=product.product_id,
            vector=embedding,
            payload=payload,
        )
        await self._client.upsert(
            collection_name=self._collection,
            points=[point],
        )

    async def delete_product(self, product_id: int) -> None:
        await self._client.delete(
            collection_name=self._collection,
            points_selector=[product_id],
        )

    async def search(
        self, query_embedding: list[float], top_k: int = 5, score_threshold: float = 0.5
    ) -> list[ProductResult]:
        results = await self._client.query_points(
            collection_name=self._collection,
            query=query_embedding,
            query_filter=Filter(
                must=[FieldCondition(key="is_active", match=MatchValue(value=True))]
            ),
            limit=top_k,
            score_threshold=score_threshold,
            with_payload=True,
        )

        return [self._to_result(point.payload or {}, point.score) for point in results.points]

    async def get_products(self, product_ids: list[int]) -> list[ProductResult]:
        records = await self._client.retrieve(
            collection_name=self._collection,
            ids=product_ids,
            with_payload=True,
            with_vectors=False,
        )
        payloads = [record.payload or {} for record in records]
        # เงื่อนไขเดียวกับ query_filter ของ search
        return [self._to_result(p, 0.0) for p in payloads if p.get("is_active") is True]

    @staticmethod
    def _to_result(payload: dict, score: float) -> ProductResult:
        return ProductResult(
            product_id=payload.get("product_id", 0),
            name=payload.get("name", ""),
            description=payload.get("description", ""),
            min_price=payload.get("min_price", 0.0),
            relevance_score=score,
            variants=payload.get("variants", []),
        )

    async def get_product(self, product_id: int) -> ProductDocument | None:
        """คืน None เฉพาะเมื่อไม่มีสินค้านี้ใน collection จริงๆ — error อื่นโยนออกไปให้ผู้เรียกตัดสินใจ

        WHY ห้ามกลืน error เป็น None? consumer จะเข้าใจว่า "ยังไม่มีสินค้า" แล้วสร้าง document ใหม่
        ที่มีแค่ชื่อกับคำอธิบายไปเขียนทับของเดิม → variant, ราคา, category หายทั้งก้อนตอน Qdrant สะดุด
        """
        results = await self._client.retrieve(
            collection_name=self._collection,
            ids=[product_id],
            with_payload=True,
            with_vectors=False,
        )
        if not results:
            return None

        payload = results[0].payload or {}
        variants = []
        for v in payload.get("variants", []):
            variants.append(
                VariantInfo(
                    variant_id=v.get("variant_id", 0),
                    sku=v.get("sku", ""),
                    name=v.get("name", ""),
                    price=v.get("price", 0.0),
                    # ไม่มีคีย์ = ไม่รู้ ห้ามเดาเป็น 0 เพราะ event ถัดไปจะเขียน 0 กลับลงไปเป็น "ของหมด"
                    stock=v.get("stock"),
                    # point ที่เขียนก่อนมี field นี้ไม่มีคีย์ → ถือว่า active ตามค่า default ของ VariantInfo
                    is_active=v.get("is_active", True),
                    attributes=v.get("attributes", {}),
                    updated_at=v.get("updated_at") or {},
                )
            )

        return ProductDocument(
            product_id=payload.get("product_id", product_id),
            name=payload.get("name", ""),
            description=payload.get("description", ""),
            categories=payload.get("categories", []),
            variants=variants,
            is_active=payload.get("is_active", True),
            updated_at=payload.get("updated_at") or {},
        )
