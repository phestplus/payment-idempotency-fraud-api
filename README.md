# Idempotent Payment Processing API with Fraud Rule Engine

A payment API in Go that survives client retries without double-charging, and screens every attempt through an explainable, rule-based fraud check before it reaches the (mock) processor. Built to prove I understand the two problems that actually break payment systems in production: unsafe retries and untraceable fraud decisions.

## A mock-data-only disclaimer, upfront

Nothing in this project touches a real payment processor, a real card number, or real customer data. `internal/processor` simulates a card network call with fake latency and a well-known test-card convention (see below). Amounts, customer IDs, and card digits used anywhere in this repo, in tests, in the simulation, are entirely made up.

## The problem

1. **Unsafe retries.** A client on a flaky network has no way to know whether a "charge this card" request it never got a response for actually succeeded. It has to retry to be safe, but a naive retry is a second charge for the same purchase.
2. **The harder version of the same problem: a genuine race.** Two requests carrying the same idempotency key can arrive at nearly the same instant, not a sequential retry but true concurrency, for example a double-tapped submit button, or a client's own retry logic firing before the first attempt's response even comes back. Handling the sequential case alone isn't enough.
3. **Fraud decisions need to be explainable.** A denied customer needs an answer, a support agent needs to be able to see why a charge was flagged, and a dispute or audit needs a record of the decision. A fraud system that can't produce a reason isn't usable in a real payment flow.

## What I built

- **`internal/idempotency`**: a claim-and-wait store keyed by a client-supplied `Idempotency-Key` header. The first request for a key processes for real; every other request for that same key, whether it arrives one millisecond later (a genuine race) or an hour later (a sequential retry), waits for the original to finish and replays its exact response instead of processing anything.
- **`internal/fraud`**: four explainable scoring rules (unusually high amount, suspiciously round amount, too many attempts from one customer in a short window, a new customer's first transaction being unusually large) that combine into a score and a decision: approve, flag for review, or deny.
- **`internal/processor`**: a mock card-network call, deterministic enough to test both the approval and decline paths on purpose.
- **`internal/audit`**: an append-only log of every decision, approved, denied for fraud, declined by the processor, or replayed from an idempotency key, retrievable per customer.

## Why I made each choice the way I did

**A claim-and-wait store instead of a simple "have I seen this key" check.** The obvious naive implementation is a map from key to response: check it first, if present return it, if not process and store the result. That handles a sequential retry but not a race, two concurrent requests can both miss the map at the same instant and both process for real. The store here claims a key atomically (under one lock) the moment the first request sees it, and every other request for that key blocks on a channel until the claim is complete, then reads the stored result. Verified with a test that fires 50 goroutines at the same key simultaneously and asserts exactly one of them actually processed.

**Rules over a trained model for fraud.** Explained in full in `internal/fraud/engine.go`'s package comment: a rule producing "declined: amount exceeds the $5,000.00 threshold" is something a support agent can read to a customer and I can reproduce by hand, a model's score generally isn't. The honest trade-off is that rules only catch patterns someone thought to write down in advance.

**A single mutex protecting the fraud engine's per-customer history, and a single mutex in the idempotency store.** Same trade-off documented in [[api-gateway-circuit-breaker]] for its rate limiter and [[llm-gateway]] for its cache: simple and correct at this scale, would need sharding or a shared store to run as multiple replicas without each replica tracking its own separate view of a customer's history.

**Always returning 201 Created, even for a declined payment.** A payment *attempt* resource is created whether the outcome is approved or declined, the decline itself isn't a malformed request, it's a business decision recorded in the response body's `status` field. A 4xx status is reserved for things actually wrong with the request (a missing idempotency key, invalid fields), not for "the fraud engine said no."

**A test-card convention in the mock processor.** `internal/processor` declines any charge on a card ending in `0002`, the same convention real processors like Stripe use for test cards. That makes the decline path reachable on purpose in tests and the simulation, instead of only by chance, without needing any real processor integration.

**Idempotent replays are recorded in the audit log too, marked `replayed: true`.** A real audit trail needs to answer "was this actually charged, or just replayed" for every request that hit the API, not only the ones that did real work.

## Architecture

```mermaid
flowchart TD
    Client -->|POST /payments, Idempotency-Key| Store{idempotency.Begin}
    Store -->|new key| Process[Fraud check + mock charge]
    Store -->|existing key| Wait[Wait for the original to complete]
    Wait -->|replay stored response| Client
    Process --> Fraud[fraud.Assess]
    Fraud -->|deny| Audit[(Audit log)]
    Fraud -->|approve| Processor[processor.Charge]
    Processor --> Audit
    Audit --> Client
```

## Endpoints

| Method | Path | Behavior |
|---|---|---|
| `POST` | `/payments` | Process (or safely replay) a payment attempt. Requires `Idempotency-Key` header |
| `GET` | `/audit/{customerID}` | Every recorded decision for that customer |
| `GET` | `/healthz` | Liveness check |
| `GET` | `/metrics` | Prometheus metrics |

## Running it

```bash
make up         # docker compose up -d --build
make simulate    # runs the end-to-end simulation against the running stack
make down        # tears everything down
```

Without Docker, the same binary runs directly:

```bash
go run ./cmd/server &
go run ./cmd/simulate
```

`cmd/simulate` runs eight phases against the real, running server over HTTP:

1. Waits for the service to become healthy.
2. Confirms a legitimate payment is approved.
3. Fires 20 concurrent requests with the same idempotency key and confirms every single one returns the same payment ID, with exactly 1 non-replayed and 19 replayed entries in the audit log.
4. Confirms a retry after completion replays the original response instead of charging again.
5. Confirms reusing a key with a different request body is rejected with a 409.
6. Confirms a $9,000 charge is denied for fraud, with reasons.
7. Confirms the mock test-decline card is correctly declined by the processor.
8. Fires 4 rapid attempts from one customer and confirms the velocity rule flags the pattern.

## Testing

`make test` runs the full unit test suite, 27 tests, with no external dependencies:

- **`internal/idempotency`** (4 tests): first call claims, a retry after completion replays the stored response, a reused key with a different body is a conflict, and 50 concurrent goroutines racing the same key result in exactly 1 real claim.
- **`internal/fraud`** (8 tests): clean approval, high-amount denial, round-amount flagging, velocity triggering and correctly ignoring attempts outside its window, the new-customer rule and correctly not re-triggering on a second transaction, and combined signals reaching the review band together.
- **`internal/processor`** (2 tests): default approval, the known test card declining.
- **`internal/audit`** (3 tests): recording and per-customer filtering, an unknown customer returning empty, safe concurrent writes.
- **`internal/api`** (9 tests, integration-level against the real handler): missing idempotency key, missing required fields, a clean approval, fraud denial never calling the processor, a processor decline surfacing its reason, key reuse conflict, a sequential retry replaying the same response with the processor called only once, 20 concurrent HTTP requests against a real `httptest.Server` resulting in exactly one real charge, and audit retrieval.

## CI

`.github/workflows/ci.yml`: `build-test` (build, vet, race-detector tests), `docker-build`, and `e2e`, which runs the real `docker compose` stack and `scripts/simulate.sh` on GitHub's runners, verified locally against the actual compiled binaries (without Docker) before this was ever committed.

## Known limitations (things I'd change for a real production system)

- The idempotency store and fraud engine's customer history are both in-memory and per-instance, not shared across replicas. Explained above, under "a single mutex."
- Completed idempotency records are never evicted, a real system would expire them after some retention window (Stripe, for reference, keeps idempotency keys for 24 hours) instead of holding every one forever.
- The fraud engine only sees rules I wrote in advance, explained above, under "rules over a trained model."
- The mock processor's decline logic is a single hardcoded test card, not a realistic distribution of real-world decline reasons (insufficient funds, expired card, network error).
- No authentication on the API itself, out of scope here since [[api-gateway-circuit-breaker]] already covers building that, and a real deployment of this API would sit behind something like it.
