"""QdrantVectorStore กับ client ปลอม และกับ Qdrant ในหน่วยความจำ"""

import asyncio
from types import SimpleNamespace

import pytest
from qdrant_client import AsyncQdrantClient

from app.adapter.repository.qdrant_store import CollectionDimensionError, QdrantVectorStore
from app.config import settings
from app.core.domain.models import ProductDocument, VariantInfo


class FakeQdrantClient:
    def __init__(self, error=None):
        self.points = {}
        self.error = error

    async def upsert(self, collection_name, points):
        for p in points:
            self.points[p.id] = p.payload

    async def retrieve(self, collection_name, ids, with_payload, with_vectors):
        if self.error:
            raise self.error
        return [SimpleNamespace(payload=self.points[i]) for i in ids if i in self.points]


def test_variant_fields_survive_round_trip():
    # ทุก event ของ consumer คือ อ่าน → แก้ → เขียนทับ field ไหนไม่ได้เก็บจะถูกรีเซ็ตทุกรอบ
    client = FakeQdrantClient()
    store = QdrantVectorStore(client)
    product = ProductDocument(
        product_id=42,
        name="เสื้อยืด",
        description="cotton",
        variants=[
            VariantInfo(
                variant_id=7,
                sku="TS-M",
                name="M",
                price=199.0,
                stock=5,
                is_active=False,
                attributes={"size": "M"},
                updated_at={"stock": "2026-12-23T10:00:00+07:00"},
            )
        ],
        updated_at={"is_active": "2026-12-23T10:00:00+07:00"},
    )

    asyncio.run(store.upsert_product(product, [0.0]))
    got = asyncio.run(store.get_product(42))

    assert got == product


def test_point_written_before_variant_fields_defaults_to_active():
    client = FakeQdrantClient()
    client.points[42] = {
        "product_id": 42,
        "name": "เก่า",
        "description": "",
        "variants": [{"variant_id": 7, "name": "M", "price": 1.0, "stock": 1, "attributes": {}}],
    }

    got = asyncio.run(QdrantVectorStore(client).get_product(42))

    assert got.variants[0].sku == ""
    assert got.variants[0].is_active is True


def test_get_product_returns_none_only_when_missing():
    assert asyncio.run(QdrantVectorStore(FakeQdrantClient()).get_product(42)) is None


def test_get_product_raises_on_client_error():
    store = QdrantVectorStore(FakeQdrantClient(error=ConnectionError("qdrant down")))

    with pytest.raises(ConnectionError):
        asyncio.run(store.get_product(42))


def test_unknown_stock_stays_unknown_after_round_trip():
    # ถ้าอ่านเป็น 0 event ถัดไป (เช่นเปลี่ยนราคา) จะเขียน 0 กลับลงไป แล้ว AI บอกว่าหมดทั้งที่ไม่มีใครรู้
    client = FakeQdrantClient()
    client.points[42] = {"product_id": 42, "variants": [{"variant_id": 7, "price": 1.0}]}
    store = QdrantVectorStore(client)

    asyncio.run(store.upsert_product(asyncio.run(store.get_product(42)), [0.0]))

    assert client.points[42]["variants"][0]["stock"] is None


# --- ensure_collection กับ Qdrant ในหน่วยความจำ ---


@pytest.fixture
def indexed(monkeypatch):
    """collection 3 มิติที่มีสินค้าอยู่แล้วหนึ่งชิ้น"""
    monkeypatch.setattr(settings, "EMBEDDING_DIM", 3)
    client = AsyncQdrantClient(":memory:")
    store = QdrantVectorStore(client)
    asyncio.run(store.ensure_collection())
    product = ProductDocument(product_id=42, name="เสื้อยืด", description="cotton")
    asyncio.run(store.upsert_product(product, [1.0, 0.0, 0.0]))
    return client, store


def stored_products(client):
    return asyncio.run(client.count(settings.QDRANT_COLLECTION)).count


def test_changed_dimension_keeps_the_data_and_stops(indexed, monkeypatch):
    client, store = indexed
    monkeypatch.setattr(settings, "EMBEDDING_DIM", 4)

    error = None
    try:
        asyncio.run(store.ensure_collection())
    except Exception as e:
        error = e

    assert stored_products(client) == 1
    assert isinstance(error, CollectionDimensionError)
    # ข้อความต้องพอให้แก้ได้เลย: collection ไหน ขนาดเท่าไหร่ ต้องตั้งค่าตัวไหน
    for part in (settings.QDRANT_COLLECTION, "3", "EMBEDDING_DIM=4", "QDRANT_COLLECTION"):
        assert part in str(error)


def test_same_dimension_keeps_the_data(indexed):
    client, store = indexed

    asyncio.run(store.ensure_collection())

    assert stored_products(client) == 1


def test_unreadable_collection_stops_instead_of_starting_unchecked(indexed, monkeypatch):
    client, store = indexed

    async def fail(name):
        raise ConnectionError("qdrant down")

    monkeypatch.setattr(client, "get_collection", fail)

    with pytest.raises(ConnectionError):
        asyncio.run(store.ensure_collection())
