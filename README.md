# vihi-payment-service

Standalone payment / escrow / payout / refund / ledger service for ViHi's
payment-protected celebrations marketplace. Built on the same conventions as
`vihi-gig-service` (Go, ConnectRPC over HTTP/2, sqlx + PostgreSQL, golang-migrate,
NATS, Gitea Actions → Docker image).

## What it owns

- The full money rail in its **own database** (`vihi_payment_db`): payment
  intents, escrow holds, payouts, refunds, an append-only double-entry ledger,
  and provider payout accounts.
- A **`PaymentProvider` ports-&-adapters** seam. `MockPaymentProvider` runs the
  full advance → escrow → payout / refund loop with simulated money today
  (`PAYMENT_PROVIDER=mock`). A real PSP (Razorpay Route / Cashfree Easy Split)
  plugs in later as a single new adapter + config + signed webhook, with **no
  change** to callers, the wire contract, or the DB schema.
- The wire contract `payment.v1.PaymentService` (public) +
  `payment.v1.InternalPaymentService` (service-to-service), published via
  `vihi-gen-go`.

## Cross-service interaction

`vihi-gig-service`'s workflow engine drives money through its existing
transactional outbox → idempotent `InternalPaymentService` RPC (out), and this
service publishes provider-agnostic **internal events to NATS**
(`vihi.payment.events.v1`) that gig-service consumes to advance the booking
state machine (in). See `PIVOT_IMPLEMENTATION_PLAN.md` §2 in the monorepo root.

## Platform fee

ViHi charges the **customer** an all-inclusive fee of **up to 10%** of the
provider's price, added on top at checkout (`PAYMENT_PLATFORM_FEE_BPS=1000`).
The provider always receives their full quoted price.

## Status

This repository is the **service scaffold + CI**: a buildable HTTP/2 service
(config, DB pool, `/health`, `/ready`, graceful shutdown) and the build/push
pipeline. The payment domain (the `PaymentProvider` port, `MockPaymentProvider`,
repositories, Connect handlers, NATS publisher, migrations, account-deletion
worker) is implemented in Stage A/C per `PIVOT_IMPLEMENTATION_PLAN.md`, after the
`payment/v1` proto is published.

## Develop

```sh
cp env.example .env          # adjust as needed
make run                     # run locally (needs Postgres)
make build                   # build the binary
make migrate-up              # apply migrations (once added)
make tag                     # tag + push next patch → CI builds & pushes the image
```

## CI

`.gitea/workflows/build-push.yml` builds and pushes
`neosenth/vihi-payment-service` to Docker Hub on every `v*.*.*` tag. Required
repo/org secrets: `REPO_USER`, `REPO_PAT` (private Go modules), `DOCKER_USER`,
`DOCKER_TOKEN` (registry).
