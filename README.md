# shop_ingestor

Shopify webhook receiver, order normalization, and reconciliation for the commerce-intel
platform. See [shop_docs](https://github.com/hegarty/shop_docs) for the full architecture,
event model, and database model.

## What's here

- **`cmd/ingestor`** — HTTP server receiving Shopify webhooks (`orders/create`,
  `orders/updated`), plus a background Redpanda consumer that normalizes them.
- **`cmd/reconciler`** — polls Shopify's Admin GraphQL API for orders updated since the
  last run, the authoritative repair path for missed webhooks and downtime. Intended to
  run as a Kubernetes CronJob.
- **`cmd/migrate`** — applies/rolls back this repo's schema migrations.
- **`internal/webhook`** — HMAC verification, idempotency, archiving, publishing. No
  normalization happens synchronously in the webhook path.
- **`internal/normalize`** — Shopify Collective channel/partner classification (see the
  package doc comment and [shop_docs/docs/event-model.md](https://github.com/hegarty/shop_docs/blob/main/docs/event-model.md)
  for the citations) and money-field derivation from Shopify's GraphQL Order schema.
- **`internal/shopify`** — the Admin GraphQL client, used by both reconciliation and (to
  re-fetch full order state) the normalization consumer.
- **`internal/store`** — Postgres persistence.
- **`internal/archive`** — S3 raw-payload archival.
- **`internal/secrets`** — Secrets Manager credential resolution.

## Per-line sales and attribution

Every order upsert writes, in one transaction:
- **The order**, plus its **last-visit attribution** from Shopify's
  `customerJourneySummary.lastVisit`: source, tactic, UTM tags, referrer host and landing
  path. Query strings are never stored. It also records a channel: `paid_search`,
  `paid_social`, `paid_other`, `organic_search`, `organic_social`, `email`, `referral`,
  `direct` or `unknown`. The rules are in `normalize.Attribute`; their version is
  stored in `attribution_version`. Shopify fills the journey in asynchronously, and
  `journey_ready` is false until it has. Reconciliation re-fetches the order, which
  completes it.
- **Its lines**, replacing any already stored for that order. Each line records:
  - the variant, product and SKU sold;
  - units ordered and units kept (`current_quantity`, which excludes refunded and
    removed units);
  - the unit price;
  - every discount allocated to the line, order-level discounts included;
  - net sales (after all discounts, before tax).

  Consumers such as shop_product_portfolio read these tables for per-item sales.

Shopify only exposes this data to apps granted `read_orders`, `read_products` (the
variant and product IDs on lines) and Level 1 protected customer data access. Without
`read_all_orders`, history is limited to the last 60 days.

**Query cost:** order pages are `OrdersPageSize` orders with `LinesPageSize` lines
each, which keeps every query under Shopify's 1,000-point cost limit. Longer orders
are completed with follow-up queries.

## Shopify credentials

The ingestor uses its own Shopify app (DevMoto-Ingestor for `devmoto`) with
`read_orders` and `read_products` only, plus Level 1 protected customer data access (no
name, email, phone or address fields) and Read all orders. Its client ID and secret are in Secrets Manager at
`commerce-intel/shopify/<tenant>/ingestor` as `{"client_id": "...", "client_secret": "..."}`,
set out of band and never committed or passed through Terraform.
- **Admin API tokens.** Both binaries exchange the credentials for a short-lived token
  with Shopify's client credentials grant, at start-up so bad credentials fail the pod
  at once. The token is refreshed ten minutes before it expires, and once on a 401.
- **Scopes.** A token without `read_orders` and `read_products`, or with any `write_`
  scope, is refused, and the granted scopes are logged at start-up
  (`Shopify app scopes granted`).
- **Setting up the app** (learned on the first deployment, 2026-12-29): install it on the
  store; request Level 1 protected customer data access (without it Shopify answers "not
  approved to access the Order object"); after releasing a version with new scopes,
  approve them in the store ("Update data access"), or the token keeps the old scopes.
- **Webhooks.** Shopify signs the app's webhooks with its client secret, so the same
  secret verifies them.

## Why webhooks re-fetch via GraphQL instead of parsing the webhook body

Shopify webhook payloads are REST-shaped; the reconciliation path (and this repo's
normalization logic) is built and tested against the GraphQL Admin API's schema, which
uses different field names and requires deriving gross sales from line items rather than
reading one order-level field. Rather than maintain two divergent, only-one-of-them-tested
normalization paths, the webhook consumer treats a webhook delivery as a change
notification — verify, dedupe, archive, then re-fetch the order's current state via the
same GraphQL query reconciliation uses. See `internal/normalize/consumer.go`'s doc comment.

## Environment variables

See [shop_docs/docs/local-development.md](https://github.com/hegarty/shop_docs/blob/main/docs/local-development.md)
for the full list. Service-specific:

| Variable | Used by | Notes |
|---|---|---|
| `DATABASE_SECRET_ID` | all three | The RDS module's Secrets Manager secret (`commerce-intel/db-credentials` in eks-prod). When set, no `DATABASE_*` variable is needed and no password is ever in the environment. Unset locally: `DATABASE_HOST`, `DATABASE_PORT`, `DATABASE_NAME`, `DATABASE_USER`, `DATABASE_PASSWORD`. |
| `TENANT_ID`, `SHOPIFY_SHOP_DOMAIN` | ingestor, reconciler | The single tenant (ADR-0007). The app's credentials are read from `commerce-intel/shopify/<TENANT_ID>/ingestor`. |
| `TENANT_TIMEZONE`, `TENANT_NAME` | ingestor, reconciler | The tenant and its shop are registered at start-up if absent (orders reference `tenants`); existing rows are never changed. `TENANT_NAME` defaults to the ID. |
| `RAW_ARCHIVE_BUCKET`, `REDPANDA_BROKERS` | ingestor | The reconciler uses neither. |
| `RECONCILE_LOOKBACK_HOURS` | reconciler | Default 24 (plus a 15-minute overlap). Until a full-history run has completed with no failed order (`shopify_stores.backfilled_at`), each run fetches the whole history instead: the backfill. `read_all_orders` decides how far back Shopify returns. |

Shopify throttling (a `THROTTLED` error or HTTP 429) is waited out, from 2 s doubling to
30 s, up to six times per query, so a backfill does not fail on the cost limit.

## Multi-tenancy status

`cmd/ingestor` and `cmd/reconciler` currently build one Shopify API client from
`TENANT_ID`/`SHOPIFY_SHOP_DOMAIN` at startup — correct for the single-tenant MVP, and a
deliberate, documented simplification (see
[ADR-0007](https://github.com/hegarty/shop_docs/blob/main/docs/adr/0007-multi-tenancy-from-day-one.md)).
A second tenant needs per-message tenant resolution to the right Shopify client instead.

## Development

```bash
make test
make lint
make migrate-up   # against a local/test database only
```

## Release

Every push to `main` that passes `build` and `docker` publishes
`commerce-intel/shop-ingestor:v<date>-<sha12>` (linux/arm64, eks-prod is Graviton-only)
from the `release` job, as GitHub OIDC role `github-shop-ingestor-ecr-push` (eks-prod
`workloads/commerce-intel/github_push/shop_ingestor`). Deploying is a human PR to
`eks-prod-gitops`; the job summary carries the snippet.
