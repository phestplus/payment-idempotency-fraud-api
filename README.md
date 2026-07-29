# Idempotent Payment Processing API with Fraud Rule Engine

**Status:** Planned (build order #4)
**Stack:** Go

## Problem
Payment APIs must survive client retries on flaky networks without double-charging, and need a first line of defense against obviously fraudulent transactions.

## Planned deliverables
- Idempotency-key handling (safe retries)
- Rule-based fraud/anomaly scoring on transaction patterns (with a documented "why rules vs ML here" tradeoff)
- Audit logging of every decision
- `scripts/simulate.sh` — end-to-end script simulating concurrent duplicate requests and a mix of legitimate/suspicious transactions
- Explicit disclaimer: mock data only, no real PII/payment data
