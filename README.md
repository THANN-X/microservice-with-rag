<div align="center">

# 🛍️ Ananta — Microservices E-Commerce with RAG AI Assistant

**แพลตฟอร์มร้านค้าออนไลน์แบบ Event-Driven Microservices พร้อมผู้ช่วย AI ค้นหาสินค้าด้วยเทคนิค RAG**

*A full-stack, event-driven e-commerce platform built on a polyglot microservices architecture, featuring a multilingual RAG-powered shopping assistant.*

<br />

<!-- Tech badges -->
![Go](https://img.shields.io/badge/Go-1.25-00ADD8?style=for-the-badge&logo=go&logoColor=white)
![Python](https://img.shields.io/badge/Python-3.12-3776AB?style=for-the-badge&logo=python&logoColor=white)
![Next.js](https://img.shields.io/badge/Next.js-16-000000?style=for-the-badge&logo=next.js&logoColor=white)
![TypeScript](https://img.shields.io/badge/TypeScript-6-3178C6?style=for-the-badge&logo=typescript&logoColor=white)

![Docker](https://img.shields.io/badge/Docker-Compose-2496ED?style=for-the-badge&logo=docker&logoColor=white)
![Kafka](https://img.shields.io/badge/Apache_Kafka-KRaft-231F20?style=for-the-badge&logo=apachekafka&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-17-4169E1?style=for-the-badge&logo=postgresql&logoColor=white)
![MongoDB](https://img.shields.io/badge/MongoDB-7-47A248?style=for-the-badge&logo=mongodb&logoColor=white)
![Qdrant](https://img.shields.io/badge/Qdrant-Vector_DB-DC244C?style=for-the-badge)

![License](https://img.shields.io/badge/License-MIT-yellow?style=for-the-badge)

</div>

---

## 📑 Table of Contents

- [Overview](#-overview)
- [Key Features](#-key-features)
- [Architecture](#-architecture)
- [Tech Stack](#-tech-stack)
- [Services & Ports](#-services--ports)
- [How the RAG Assistant Works](#-how-the-rag-assistant-works)
- [Retrieval Evaluation](#-retrieval-evaluation)
- [Order Lifecycle & Events](#-order-lifecycle--events)
- [Design Patterns](#-design-patterns)
- [Project Structure](#-project-structure)
- [Getting Started](#-getting-started)
- [Environment Variables](#-environment-variables)
- [Testing](#-testing)
- [Developer Tools](#-developer-tools)
- [License](#-license)

---

## 🌊 Overview

**Ananta** is a production-style e-commerce system decomposed into independent microservices that communicate through **REST**, **gRPC**, and **asynchronous Kafka events**. Beyond a standard storefront, it ships with an **AI shopping assistant** that answers product questions in natural language (including Thai) by retrieving real catalog data from a vector database and grounding a Large Language Model's response on it — a classic **Retrieval-Augmented Generation (RAG)** pipeline.

The project is a study in real-world distributed-system concerns: eventual consistency, transactional messaging, service isolation by database, and clean, testable architecture.

### The AI assistant in action

![Recording of the AI chat: it recommends headphones, finds the cheapest one when asked "which one is cheapest?", then switches to kettles. Each answer shows product cards.](.github/assets/ai-chat-demo.gif)

A real session at normal speed, with live catalog data and Gemini answers:

1. *"Recommend some headphones"* (แนะนำหูฟังหน่อย): the answer lists headphones that are in the catalog, with product cards.
2. *"Which one is cheapest?"* (แล้วรุ่นไหนถูกที่สุด): the question never says "headphones", but the assistant [keeps the topic](#-how-the-rag-assistant-works).
3. *"Do you have kettles?"* (มีกาต้มน้ำไหม): it moves to the new topic without mixing in headphones.

The chat runs on Gemini's free tier, so a live demo can be slow or unavailable at times. It then shows a message instead of hanging.

---

## ✨ Key Features

- **🛒 Full shopping flow** — browse products, cart, checkout, and order history.
- **🤖 RAG AI assistant** — a floating chat that understands questions about your catalog and answers using live product data, powered by Google Gemini and the `BAAI/bge-m3` multilingual retrieval model. Retrieval quality is [measured, not assumed](#-retrieval-evaluation).
- **💳 Stripe payments** — real payment intents with webhook handling and a payment-timeout worker.
- **🔐 Authentication** — JWT sessions plus Google OAuth sign-in, with separate user and admin roles.
- **🗂️ Admin dashboard** — manage products, categories, attributes, orders, and admins.
- **📨 Event-driven sync** — product and order changes propagate across services via Kafka, keeping the catalog, order history, and vector store in sync.
- **🌐 API Gateway (BFF)** — a single entry point that proxies REST to backend services and bridges gRPC to the AI service.

---

## 🏗️ Architecture

The system follows a **Backend-for-Frontend (BFF)** gateway pattern. The frontend talks only to the BFF, which fans out to the appropriate microservice. Services never share a database — each owns its own data store, and cross-service data flows through Kafka events.

```mermaid
flowchart TB
    subgraph Client
        FE["🖥️ Frontend<br/>Next.js 16 · React 19"]
    end

    subgraph Gateway
        BFF["🚪 BFF / API Gateway<br/>Go · REST + gRPC"]
    end

    subgraph "Go Microservices"
        AUTH["🔐 Auth Service<br/>PostgreSQL"]
        PROD["📦 Product Service<br/>PostgreSQL · CQRS"]
        ORDER["🧾 Order Service<br/>PostgreSQL · Stripe"]
        CART["🛒 Cart Service<br/>PostgreSQL"]
        CAT["🗂️ Catalog Service<br/>MongoDB"]
        HIST["📜 Order History<br/>MongoDB"]
    end

    subgraph "AI Service (Python)"
        AI["🤖 AI Service<br/>gRPC · RAG"]
        QD["🧠 Qdrant<br/>Vector DB"]
        LLM["✨ Google Gemini"]
    end

    KAFKA{{"📨 Apache Kafka"}}

    FE -->|REST| BFF
    BFF -->|REST| AUTH & PROD & ORDER & CART & CAT & HIST
    BFF -->|gRPC| AI

    PROD -->|product.events| KAFKA
    ORDER -->|order.events| KAFKA
    KAFKA -->|consume| CAT & HIST & AI

    AI --> QD
    AI --> LLM
```

**Flow highlights**

- The **Product Service** publishes `product.events` whenever the catalog changes. The **Catalog Service** (read-optimized, MongoDB) and the **AI Service** both consume these events — the AI service re-embeds products and updates Qdrant so the assistant always searches fresh data.
- The **Order Service** uses the **Outbox pattern** to reliably publish `order.events`, which the **Order History Service** consumes to build a queryable history.

---

## 🧰 Tech Stack

| Layer | Technologies |
|---|---|
| **Frontend** | Next.js 16, React 19, TypeScript, Tailwind CSS v4, Stripe.js, Google OAuth, react-markdown |
| **Backend (Go)** | Go 1.25, GORM, gRPC, JWT, Swagger (product service) |
| **AI Service (Python)** | FastAPI, gRPC, LangChain, Google Gemini, Sentence-Transformers (`BAAI/bge-m3`), Qdrant client |
| **Databases** | PostgreSQL 17 (auth, product, order, cart), MongoDB 7 (catalog, order history), Qdrant (vectors) |
| **Messaging** | Apache Kafka (KRaft mode, no ZooKeeper) |
| **Infrastructure** | Docker & Docker Compose, pgAdmin, Kafka-UI |

---

## 🔌 Services & Ports

| Service | Tech | Data Store | Port | Protocol |
|---|---|---|---|---|
| Frontend | Next.js | — | `3000` | HTTP |
| BFF / Gateway | Go | — | `8080` | REST + gRPC |
| Auth Service | Go | PostgreSQL | `3001` | REST |
| Product Service | Go | PostgreSQL | `3002` | REST + Kafka |
| Order Service | Go | PostgreSQL | `3003` | REST + Kafka |
| Cart Service | Go | PostgreSQL | `3004` | REST |
| Catalog Service | Go | MongoDB | `3005` | Kafka consumer |
| Order History Service | Go | MongoDB | `3006` | Kafka consumer |
| AI Service | Python | Qdrant | `50051` (gRPC) / `8000` (health) | gRPC + Kafka |
| PostgreSQL | — | — | `5432` | — |
| MongoDB | — | — | `27017` | — |
| Qdrant | — | — | `6333` | — |
| Kafka | — | — | `9094` | — |
| pgAdmin | — | — | `5050` | Web UI |
| Kafka-UI | — | — | `8081` | Web UI |

---

## 🧠 How the RAG Assistant Works

The AI assistant grounds every answer on real catalog data instead of the model's memory, which reduces hallucination and keeps answers accurate to your inventory.

```mermaid
sequenceDiagram
    participant U as User
    participant BFF as BFF (gRPC)
    participant AI as AI Service
    participant Q as Qdrant
    participant G as Gemini

    U->>BFF: "Do you have blue summer dresses?"
    BFF->>AI: ChatRequest (gRPC)
    AI->>AI: Rewrite into a standalone query (Gemini, temperature 0)
    AI->>Q: Search with the rewritten query
    AI->>Q: Search with the raw question
    Q-->>AI: Two ranked lists, interleaved into top-k
    AI->>G: Prompt + retrieved products + history
    G-->>AI: Grounded natural-language answer
    AI-->>BFF: ChatResponse + ids of the products actually mentioned
    BFF-->>U: Answer + product cards
```

1. **Ingestion** — When products change, `product.events` are consumed and each product is embedded with **`BAAI/bge-m3`** (1024-dim) into the `products_bge_m3` collection in **Qdrant**.
2. **Contextualisation** — a follow-up like *"does it come in another colour?"* means nothing on its own, so a separate Gemini call rewrites it into a standalone query. That call runs at **temperature 0** — sharing the answering model's 0.7 made the same question produce a different query on every attempt — and sees only the last three turns, because older answers are long and full of product names that drag the rewrite back to the previous category. The model first labels the question `NEW` or `FOLLOW_UP`: a new subject is searched exactly as the user typed it, so no earlier constraint can leak in, while a question that never names its product (*"which one is cheapest?"*) gets the product type from the previous turn.
3. **Retrieval** — both the rewritten query **and** the user's raw question are searched, and the two ranked lists are interleaved rather than merged by score. A contaminated rewrite tends to score *higher* (more words, closer to the previous category), so sorting by score alone would push out what the user actually asked for. Cost is one extra embedding, computed locally. On a follow-up, the products recommended in the previous answer are added too, so the ones being discussed stay available even if the search misses them.
4. **Generation** — the retrieved products and the full conversation history go to **Google Gemini**, which answers grounded in that context only.
5. **Product cards** — the reply is scanned for which products were actually mentioned, matching on every word of a product name after stripping markdown, because the model routinely rewords names and wraps them in bold. Only those ids are returned to the frontend.

`RAG_TOP_K` and `RAG_SCORE_THRESHOLD` are environment variables, so retrieval can be re-tuned without rebuilding the image. See [Retrieval Evaluation](#-retrieval-evaluation) for how the current values were chosen.

> ⚠️ **Changing `EMBEDDING_MODEL` is not a one-line change.** Cosine scores are not comparable across models — `multilingual-e5-base` peaks at a threshold of 0.80 where BGE-M3 peaks at 0.45 — and a collection indexed by one model cannot be searched by another. Changing the model means a new `QDRANT_COLLECTION`, a matching `EMBEDDING_DIM`, a re-index, and a fresh threshold sweep.

---

## 📊 Retrieval Evaluation

Retrieval is the part of a RAG system that quietly decides answer quality, and `top_k` / `score_threshold` started life as magic numbers hardcoded in the first commit. They are now backed by a measurement.

### How it was measured

A **golden set of 34 Thai questions** was written against a 100-product, 6-category catalog, split into two groups that test opposite failure modes:

| Group | Example | What it catches |
|---|---|---|
| **positive** | *"noise-cancelling headphones"* | a threshold set so high it drops products that should be found |
| **negative** | *"book me a flight to Japan"* | a threshold set so low it drags irrelevant products into the prompt |

The negative group matters more than it looks. With positives alone the optimum is always `threshold = 0`, because looser always means higher recall; only negatives reveal where the useful ceiling is. Some are **hard negatives** -- *"I want to buy a house"* collides with the *Home & Kitchen* category -- and those separate good thresholds from bad ones better than anything else.

Every threshold x top_k pair was swept and scored on `hit` (recall@k), `precision@k`, `MRR`, `reject` (share of negatives correctly answered with nothing), and `F1` over hit and reject.

### Model A/B, same golden set, same 100 products

| Model | Best point | hit | prec | MRR | reject | F1 | empty results |
|---|---|---|---|---|---|---|---|
| `paraphrase-multilingual-mpnet-base-v2` *(previous)* | thr 0.45 / k 10 | 0.89 | 0.73 | 0.86 | 1.00 | 0.94 | 3 |
| `multilingual-e5-base` | thr 0.80 / k 5 | 0.96 | 0.84 | 0.94 | 1.00 | 0.98 | 1 |
| **`BAAI/bge-m3`** *(in use)* | **thr 0.45 / k 5** | **1.00** | **0.89** | **0.98** | **1.00** | **1.00** | **0** |

**BGE-M3 misses nothing across all 34 questions** -- it finds every product it should and rejects every out-of-catalog question, including the hard negatives the previous model fell for.

The interesting part is *why* the old model lost. Its ranking was usually right; its absolute scores were not. For *"looking for a laptop for video editing"* the correct products sat at ranks 1-3 with scores around 0.33, while a query using the exact catalog wording scored 0.506 -- classic behaviour for a **symmetric paraphrase** model asked to do **asymmetric retrieval** (short question against long document). No amount of threshold tuning fixes that; a retrieval-trained model does.

Two further results shaped the configuration:

- **`top_k` dropped from 15 to 5.** With BGE-M3 at threshold 0.45, `hit` and `MRR` are identical from k=5 through k=15 while `precision` falls from 0.89 to 0.79. Larger k spends tokens for nothing.
- **Thresholds do not transfer between models.** e5-base peaks at 0.80, BGE-M3 at 0.45, on identical data. Carrying a threshold across a model change silently breaks retrieval.

### What this number does not prove

> `F1 = 1.00` says as much about the test as about the model. 34 self-written questions over 100 products in six cleanly separated categories is an **easy** golden set, and the questions were written by reading the seed catalog rather than taken from real user logs. It measures "does the system behave as designed", not "does it serve real users". The honest next steps are harder questions (cross-category, misspelled, spec-level) and questions from real traffic.
>
> Only **retrieval** is measured here. Final answer quality -- faithfulness, answer relevancy -- needs an LLM-as-judge setup (RAGAS, DeepEval) and has not been done.

The sweep harness and golden set are kept out of the repository: they are per-experiment scratch that changes with every run, and the conclusions that matter are recorded in the comments in `ai_service/app/config.py`, next to the values themselves.

### When to re-run it

Score scales shift completely under any of these, and the old values stop being valid:

- changing `EMBEDDING_MODEL`
- changing `ProductDocument.to_embedding_text()` (the text that gets embedded)
- changing the collection's distance metric
- adding a large batch of products or categories

---

## 🧾 Order Lifecycle & Events

An order's state lives in the **Order Service** (PostgreSQL), while nearly everything the customer and admin look at is served from the **Order History Service** (MongoDB), a read model built purely from Kafka events.

```mermaid
stateDiagram-v2
    [*] --> PENDING: order placed
    PENDING --> CONFIRMED: stock reserved
    PENDING --> CANCELLED: reservation failed
    CONFIRMED --> AWAITING_PAYMENT: async payment, QR issued
    CONFIRMED --> PAID: charge succeeded
    AWAITING_PAYMENT --> PAID: webhook confirms payment
    AWAITING_PAYMENT --> AWAITING_PAYMENT: card declined, customer can try again
    AWAITING_PAYMENT --> CANCELLED: not paid within 30 minutes
    CONFIRMED --> CANCELLED: cancelled by user or admin
    PAID --> CANCELLED: cancelled after refund
    PAID --> COMPLETED: fulfilment (not implemented yet)
```

| Status | Meaning |
|---|---|
| `PENDING` | placed, waiting for the stock reservation result |
| `CONFIRMED` | stock reserved successfully |
| `AWAITING_PAYMENT` | async payment in flight (PromptPay QR issued, result unknown) |
| `PAID` | payment succeeded |
| `CANCELLED` | terminal; no transition out |
| `COMPLETED` | terminal; reserved for a fulfilment flow that does not exist yet |

Events on the `order.events` topic:

| Event | Raised when | Consumed by |
|---|---|---|
| `ORDER_CREATED` | order placed | product service (reserve stock), order history |
| `ORDER_CONFIRMED` | stock reserved | order history |
| `ORDER_AWAITING_PAYMENT` | QR issued, awaiting payment | order history |
| `ORDER_PAID` | payment confirmed | order history |
| `ORDER_RESERVATION_FAILED` | stock insufficient, order cancelled | order history |
| `ORDER_CANCELLED` | cancelled after stock was reserved | product service (**releases stock**), order history |

Two rules are worth knowing before adding an event:

**A state transition that raises no event is a silent bug.** The read model never queries the order service after the fact, so a transition that changes status without publishing leaves it permanently stale -- customers see "awaiting processing" for a dead order, admins see "confirmed" for one that is paid. Nothing crashes, nothing logs, and no replay repairs it, because the event was never published in the first place. `order_status_events_test.go` exists to pin this down.

**`ORDER_CANCELLED` is a command, not a notification.** Product service consumes it and increases stock immediately. An order cancelled because stock was *insufficient* never took stock, so reusing that event would inflate inventory -- hence the separate `ORDER_RESERVATION_FAILED`, which deliberately carries no item list so it cannot be wired up to release stock by accident.

Consumers deduplicate on the `EventID` header (the outbox row's UUID), never on the Kafka offset: offsets restart from zero when a topic or cluster is recreated, which would make a *new* event look like one already processed and drop it silently.

---

## 🎯 Design Patterns

This project intentionally applies several architecture and distributed-system patterns:

- **Hexagonal Architecture (Ports & Adapters)** — every service separates its `core` (domain, ports, services) from `adapters` (HTTP, repositories, messaging), making business logic framework-agnostic and testable.
- **CQRS** — read and write paths are split into `command` and `query` services (see product and cart services).
- **Outbox / Inbox Pattern** — reliable, exactly-once-style messaging: events are written to an outbox in the same DB transaction and published by a background worker; consumers dedupe via an inbox keyed on the producer's `EventID` header, which stays unique across topic recreation and replays.
- **Backend-for-Frontend (BFF)** — a single gateway tailors and aggregates backend calls for the frontend.
- **Database-per-Service** — each service owns its data (PostgreSQL or MongoDB), enforcing loose coupling.

---

## 📂 Project Structure

```
microservice-with-rag/
├── backend/
│   ├── bff/                      # API Gateway (REST proxy + gRPC client to AI)
│   ├── pkg/                      # Shared Go libraries (logs, events, jwt, db, middleware)
│   └── services/
│       ├── auth_service/         # Go · PostgreSQL · JWT + Google OAuth
│       ├── product_service/      # Go · PostgreSQL · CQRS · Outbox · Swagger
│       ├── order_service/        # Go · PostgreSQL · Stripe · Outbox/Inbox
│       ├── cart_service/         # Go · PostgreSQL
│       ├── catalog_service/      # Go · MongoDB · Kafka consumer
│       ├── order_history_service/# Go · MongoDB · Kafka consumer
│       └── ai_service/           # Python · gRPC · RAG (Qdrant + Gemini)
├── frontend/                     # Next.js 16 · React 19 · Tailwind v4
├── docker-entrypoint-initdb.d/   # Multi-database Postgres init script
├── docker-compose.yml            # Services shared by dev and prod
├── docker-compose.override.yml   # Dev additions (published ports, frontend hot reload), auto-loaded
└── docker-compose.prod.yml       # Prod additions (standalone frontend, no admin tools, log rotation)
```

---

## 🚀 Getting Started

### Prerequisites

- [Docker](https://www.docker.com/) & Docker Compose
- [Node.js](https://nodejs.org/) 20+ (to run the frontend locally)
- A **Google Gemini API key** (for the AI assistant)
- A **Stripe** account with test keys (for checkout)

### 1. Clone the repository

```bash
git clone https://github.com/THANN-X/microservice-with-rag.git
cd microservice-with-rag
```

### 2. Configure environment

Create a `.env` file in the project root (see [Environment Variables](#-environment-variables) below).

### 3. Start the stack

There are two modes, built from the same `docker-compose.yml`:

| File | Used by | Adds |
|---|---|---|
| `docker-compose.yml` | both | every service, volume, healthcheck and `depends_on` |
| `docker-compose.override.yml` | dev (loaded automatically) | published ports for the frontend, BFF, Postgres, Mongo, Kafka, Qdrant, pgAdmin, Kafka UI; frontend dev server with hot reload |
| `docker-compose.prod.yml` | prod (named with `-f`) | frontend and BFF on `127.0.0.1` only, standalone frontend image, real Stripe gateway enforced, pgAdmin / Kafka UI disabled, log rotation |

**Development**

```bash
docker compose up --build
```

The app is at **http://localhost:3000**, with the BFF on `:8080`, pgAdmin on `:5050`, Kafka UI on `:8081`, Postgres `:5432`, Mongo `:27017`, Kafka `:9094` and Qdrant `:6333`. Those database and admin ports are bound to `127.0.0.1`, so they are reachable from your machine but not from other devices on the same network (Kafka and Qdrant have no authentication). The frontend container mounts `./frontend`, so edits show up without a rebuild; `NEXT_PUBLIC_*` values come from `frontend/.env.local` as they do with a local `npm run dev`. It runs `next dev --webpack` with polling, because Docker Desktop on Windows does not pass file-change events through a bind mount and Turbopack never sees the edits. After changing `frontend/package.json`, start it with `docker compose up --build -V frontend-app`: `node_modules` lives in an anonymous volume, and without `-V` Compose keeps the old one even though the image was rebuilt.

The Go services are rebuilt images in both modes (no hot reload): re-run `docker compose up --build <service>` after changing one.

**Production**

```bash
docker compose -f docker-compose.yml -f docker-compose.prod.yml up -d --build
```

Only the frontend (`127.0.0.1:3000`) and the BFF (`127.0.0.1:8080`) are published, and only on the server itself; databases, Kafka and Qdrant talk over the internal network only. **Nothing is reachable from outside until a reverse proxy on the same host** terminates TLS and forwards to those two ports. Publishing them on every interface would let visitors skip the proxy and use plain HTTP. The proxy is not part of this repository yet. Running directly on the host, it forwards to `127.0.0.1`; running as a container, it has to join this Compose network and use `frontend-app:3000` and `bff-service-app:8080`, because `127.0.0.1` there means the proxy's own container. pgAdmin and Kafka UI are not started; add `--profile tools` if you need them temporarily, which publishes them on `127.0.0.1:5050` and `127.0.0.1:8081` only (on a remote server, reach them through an SSH tunnel). `BFF_URL` and every `NEXT_PUBLIC_*` value are baked into the frontend bundle at build time from the root `.env`, so changing one means rebuilding the image, not just restarting it. Prod also ignores `PAYMENT_GATEWAY` from `.env` and always uses Stripe, because the stub gateway approves every charge and accepts unsigned webhooks.

Every `NEXT_PUBLIC_*` key and `ALLOWED_ORIGINS` is required: Compose stops with an error naming the missing one, instead of shipping a frontend with empty Google, Stripe or Cloudinary settings, or a chat page that calls `localhost` on the visitor's machine. Compose only checks that a value exists, and `.env.example` contains `localhost` addresses for trying prod on your own machine, so on a server replace these two before building:

```env
NEXT_PUBLIC_BFF_URL=https://api.your-domain.example   # what visitors' browsers call for /chat
ALLOWED_ORIGINS=https://your-domain.example           # the frontend origin the BFF accepts (CORS)
```

Every application image runs as a non-root user (UID `10001`, `node` for the frontend). A one-shot `ai-cache-init` container hands the model cache volume to that user before the AI service starts, so a cache downloaded by an older root-run image keeps working without re-downloading the ~2GB model.

### 4. Run the frontend outside Docker (optional)

```bash
cd frontend
npm install
npm run dev
```

Stop the container first (`docker compose stop frontend-app`), since both use port 3000. To try the production build locally, run `npm run build && npm start`. The build uses `output: "standalone"`, so `npm start` runs `.next/standalone/server.js` rather than `next start`; a `postbuild` step copies `.next/static` (and `public/`, if present) next to it.

### 5. Stripe webhooks in local development

Payment confirmation arrives by webhook, not by the checkout response, so an order stays at `AWAITING_PAYMENT` until Stripe calls back. Forward events to the gateway with the Stripe CLI:

```bash
stripe listen --events payment_intent.succeeded,payment_intent.payment_failed --forward-to localhost:8080/webhook/payment
```

Put the signing secret it prints into `STRIPE_WEBHOOK_SECRET`, then run `docker compose up -d order-service-app`; `docker restart` keeps the old value. The CLI has to listen on the same Stripe account or sandbox that `STRIPE_SECRET_KEY` belongs to, otherwise no event arrives. In PowerShell, quote the `--events` value, and use `stripe.cmd` if running scripts is disabled.

Two things about this endpoint are deliberate: it is exempt from gateway auth (Stripe has no session, the HMAC signature is the authentication), and it answers **200 to event types it does not handle**. Returning an error for those would make Stripe retry with exponential backoff for days and eventually disable the endpoint.

---

## 🔑 Environment Variables

Create a `.env` file in the root. Below are the keys referenced by `docker-compose.yml` — fill in your own values:

```env
# --- PostgreSQL ---
POSTGRES_USER=postgres
POSTGRES_PASSWORD=your_password
POSTGRES_DB_NAMES=auth_db,product_db,order_db,cart_db
APP_DB_USER=your_app_user
APP_DB_PASSWORD=your_app_password

# --- pgAdmin ---
PGADMIN_EMAIL=admin@example.com
PGADMIN_PASSWORD=admin

# --- MongoDB ---
MONGO_USER=admin
MONGO_PASSWORD=your_mongo_password

# --- Auth ---
JWT_SECRET=your_jwt_secret
# required: same value as NEXT_PUBLIC_GOOGLE_CLIENT_ID, auth-service refuses to start without it
GOOGLE_CLIENT_ID=your_google_client_id
# sent as the X-Admin-Secret header on POST /api/auth/admin/register
ADMIN_SECRET_KEY=your_admin_secret_key

# --- Payments ---
STRIPE_SECRET_KEY=sk_test_xxx
STRIPE_WEBHOOK_SECRET=whsec_xxx
# leave empty to use Stripe; "stub" = fake gateway for local dev only
PAYMENT_GATEWAY=

# --- AI Service ---
GOOGLE_API_KEY=your_gemini_api_key
GEMINI_MODEL=gemini-3.1-flash-lite

# --- AI Service: embeddings and retrieval (optional, defaults shown) ---
# these three must always agree: model, its dimension, and a collection indexed with it
EMBEDDING_MODEL=BAAI/bge-m3
EMBEDDING_DIM=1024
QDRANT_COLLECTION=products_bge_m3
# tunable without rebuilding the image -- see Retrieval Evaluation for how these were chosen
RAG_TOP_K=5
RAG_SCORE_THRESHOLD=0.45

# --- AI Service: cost limits (optional, defaults shown) ---
CHAT_LIMIT_PER_MINUTE=3          # questions per client (by IP) per minute
CHAT_LIMIT_PER_DAY=30            # questions per client per 24 hours
CHAT_DAILY_TOTAL_LIMIT=200       # questions per day for everyone together, 0 = AI chat off
CHAT_MAX_MESSAGE_CHARS=500       # characters, not bytes; also in frontend/src/lib/chat-limits.ts
CHAT_MAX_SESSION_ID_CHARS=64
CHAT_ANSWER_MAX_TOKENS=1024      # output tokens, including any the model spends thinking
CHAT_REWRITE_MAX_TOKENS=256
CHAT_REWRITE_TIMEOUT_SECONDS=8   # whole rewrite call; after that: search as typed, keep previous products
CHAT_ANSWER_IDLE_TIMEOUT_SECONDS=15  # wait for the first piece of the answer, and between pieces
# TRUSTED_PROXIES=               # leave unset: nobody in dev, Docker's private ranges in prod
```

`.env.example` in the project root lists every key with placeholder values -- copy it to `.env` to get started.

> 🔒 **Secrets have no defaults.** `POSTGRES_PASSWORD`, `APP_DB_PASSWORD`, `MONGO_PASSWORD`, `JWT_SECRET` and `ADMIN_SECRET_KEY` must be set. A hard-coded fallback would be readable by anyone with the repo -- a known `JWT_SECRET` lets them forge tokens -- so a missing value stops startup instead: `docker compose` refuses to run and names the variable, and a Go service started directly panics with `<VAR> is required`.
>
> - `JWT_SECRET` must be the same value for auth-service and the BFF (generate one with `openssl rand -hex 32`).
> - `MONGO_PASSWORD` must match the password the `mongo_data` volume was first created with, because Mongo only applies it on first init. Volumes created before this change used `password`; setting a new value without recreating the volume (or running `db.changeUserPassword` first) makes catalog-service and order-history-service fail with `Authentication failed`. It also goes into a connection URI, so avoid `@ : / ?`.
> - **Payments must be configured on purpose.** order-service refuses to start unless it has either both `STRIPE_SECRET_KEY` and `STRIPE_WEBHOOK_SECRET`, or neither plus `PAYMENT_GATEWAY=stub`. It used to fall back to the stub silently, and the stub approves every charge and trusts any webhook body, so anyone could mark an order paid. A key without its webhook secret is also refused: Stripe would charge the card, every webhook would fail verification, and the payment timeout would cancel the paid order 30 minutes later. Use `sk_test_` keys for a public demo; a `sk_live_` key logs a warning at startup because it charges real cards.

> 💸 **What the public chat can use.** `/chat` needs no login, so these limits stop one visitor from using up Gemini for everyone. On the free tier that means the shared quota; on a paid project it means the bill. The defaults fit the free tier of `gemini-3.1-flash-lite` as shown in AI Studio in December 2026: 15 requests per minute and 500 per day for the whole project. One question makes up to 2 Gemini calls, so 200 questions a day is at most 400 calls (a call that fails may be tried once more), and two visitors asking as fast as they can (3 questions a minute each) stay at 12 calls a minute. On a paid project the same limits cap the worst case at roughly $2.6 a day.
>
> A request passes them in this order: per-client limit (BFF, `429` with `Retry-After`), message length (BFF, `400`, checked again in the AI service), the shared daily cap (AI service, answers with a friendly message and makes no Gemini call), then the output token limit on each Gemini call.
>
> - **Google's quota can still run out first**, for example with three busy visitors in the same minute. The chat then says that many people are using it, instead of showing an error.
> - **An overloaded Gemini shows an error instead of hanging.** Rewriting a follow-up may take 8 seconds, then the question is searched as typed. Without the rewrite it is not known whether the subject changed, so the products from the previous answer stay in the context too. The answer may go 15 seconds without sending anything, so the error message appears about 23 seconds after the question at worst, plus the product search. A long answer that keeps arriving is not cut off until the BFF's limit of 2 minutes. Google's client library retries a `503` silently for up to 10 minutes by default; that is turned off, which leaves at most one logged retry per call.
> - **The counters are in memory.** Restarting the BFF resets the per-client counts and restarting the AI service resets the daily cap, so the worst case for one day is the cap multiplied by the number of starts. Two instances would each count on their own.
> - **`TRUSTED_PROXIES` decides who is counted.** Behind a reverse proxy every connection comes from the proxy, so the BFF reads `X-Forwarded-For` from right to left and takes the first address that is not a trusted proxy. A value the visitor sends is to the left of that and never used. The prod default trusts Docker's private ranges, which is safe only because the BFF is published on `127.0.0.1`. The general limit on every route (500 requests per minute per visitor) counts the same way, so the reverse proxy must set `X-Forwarded-For` for the frontend as well: Next.js passes the header on but does not add it. Requests without it, such as product data the frontend fetches while rendering a page, share a separate 5000 per minute.
> - **Every Gemini call logs its tokens**, so the real cost can be measured: `docker logs ai-service-app | grep "Gemini usage"`.

> ⚠️ **Never commit your `.env`.** It is already excluded via `.gitignore`.

> ⚠️ **The root `.env` wins over everything else.** The same AI settings exist in three places and the precedence is not the obvious one:
>
> | Location | When it applies |
> |---|---|
> | **root `.env`** | substituted into `${VAR}` by Compose -- **overrides everything when running via `docker compose`** |
> | `docker-compose.yml` | its `${VAR:-default}` fallbacks apply only when the root `.env` does not set that key |
> | `app/config.py` | code defaults, used only when the service runs outside Compose |
> | `ai_service/.env` | read only when running the service directly, never by Compose |
>
> Editing `config.py` while the root `.env` still pins the old model leaves the service running the old model with no error anywhere. Verify what actually took effect:
>
> ```bash
> docker exec ai-service-app printenv | grep -E 'EMBEDDING|QDRANT_COLLECTION|RAG_|CHAT_'
> ```

---

## 🧪 Testing

Each Go service is its own module, so tests run per module:

```bash
cd backend/services/order_service && go test ./...
cd backend/services/cart_service  && go test ./...
```

Current coverage is thin and deliberate rather than broad: the Stripe gateway adapter, the cart command and query services, and the order domain's state transitions. That last one guards a failure that is invisible at runtime -- a transition that changes status without publishing an event breaks nothing until someone notices a stale order page days later.

Frontend type checking:

```bash
cd frontend && npx tsc --noEmit
```

---

## 🛠️ Developer Tools

Once the stack is running, these dashboards are available:

| Tool | URL | Purpose |
|---|---|---|
| **pgAdmin** | http://localhost:5050 | Inspect PostgreSQL databases |
| **Kafka-UI** | http://localhost:8081 | View topics, messages, and consumer groups |
| **Swagger** | via product service | Explore the product API |

### Command-line tools

```bash
cd backend/services/order_service
go run ./cmd/backfill                # dry run: report what would be published
go run ./cmd/backfill -apply         # write the events to the outbox
go run ./cmd/backfill -resync-paid   # also re-emit ORDER_PAID for paid orders
```

`cmd/backfill` repairs order-history documents left stale by transitions that used to change status without publishing an event. It writes into the outbox rather than touching MongoDB directly, so the events travel the normal pipeline and leave an audit trail. It only ever emits event types the product service does not consume, so it cannot trigger a stock release.

---

## 📄 License

This project is licensed under the MIT License — see the [LICENSE](LICENSE) file for details.

---

<div align="center">

Built with ☕ and a lot of `docker compose up` by [**THANN-X**](https://github.com/THANN-X)

⭐ If you find this project useful, consider giving it a star!

</div>
