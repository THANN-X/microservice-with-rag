"""QdrantVectorStore.get_product / upsert_product กับ client ปลอม"""

import asyncio
from types import SimpleNamespace

import pytest

from app.adapter.repository.qdrant_store import QdrantVectorStore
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
            )
        ],
    )

    asyncio.run(store.upsert_product(product, [0.0]))
    got = asyncio.run(store.get_product(42))

    assert got.variants == product.variants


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
