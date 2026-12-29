// Command reconciler polls Shopify's Admin GraphQL API for orders updated
// since the last successful run and normalizes them directly — the
// authoritative repair path for missed webhooks, downtime, and Shopify's
// own eventual consistency. Intended to run as a Kubernetes CronJob. See
// shop_docs/docs/architecture.md.
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/hegarty/shop_platform/config"
	"github.com/hegarty/shop_platform/logging"

	"github.com/hegarty/shop_ingestor/internal/dbconn"
	"github.com/hegarty/shop_ingestor/internal/normalize"
	"github.com/hegarty/shop_ingestor/internal/secrets"
	"github.com/hegarty/shop_ingestor/internal/shopify"
	"github.com/hegarty/shop_ingestor/internal/store"
)

// overlapWindow protects against clock skew and Shopify's own eventual
// consistency — reconciliation always looks slightly further back than the
// exact last-success timestamp. See shop_docs/docs/architecture.md.
const overlapWindow = 15 * time.Minute

// backfillFrom predates any Shopify order.
var backfillFrom = time.Date(2006, 1, 1, 0, 0, 0, 0, time.UTC)

func main() {
	logger := logging.New("shop-reconciler", slog.LevelInfo)
	slog.SetDefault(logger)

	l := config.NewLoader()
	dbSettings := dbconn.Load(l)
	awsRegion := l.StringDefault("AWS_REGION", "us-east-1")
	tenantID := l.String("TENANT_ID")
	tenantName := l.StringDefault("TENANT_NAME", "")
	tenantTimezone := l.String("TENANT_TIMEZONE")
	shopDomain := l.String("SHOPIFY_SHOP_DOMAIN")
	// A backfill is a run with a long lookback (shop_docs ADR-0021): every
	// order updated in that window is fetched and upserted, idempotently.
	lookbackHours := l.IntDefault("RECONCILE_LOOKBACK_HOURS", 24)
	if err := l.Err(); err != nil {
		logger.Error("configuration error", slog.Any("error", err))
		os.Exit(1)
	}

	ctx := context.Background()

	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(awsRegion))
	if err != nil {
		logger.Error("aws config load failed", slog.Any("error", err))
		os.Exit(1)
	}
	sm := secretsmanager.NewFromConfig(awsCfg)

	pool, err := dbSettings.Connect(ctx, sm)
	if err != nil {
		logger.Error("db connect failed", slog.Any("error", err))
		os.Exit(1)
	}
	defer pool.Close()
	if err := store.RegisterTenant(ctx, pool, store.Tenant{ID: tenantID, Name: tenantName, Timezone: tenantTimezone, ShopDomain: shopDomain}); err != nil {
		logger.Error("tenant registration failed", slog.Any("error", err))
		os.Exit(1)
	}

	creds, err := secrets.NewResolver(sm).ShopifyCredentials(ctx, tenantID)
	if err != nil {
		logger.Error("failed to load Shopify app credentials", slog.Any("error", err))
		os.Exit(1)
	}
	tokens, err := shopify.NewClientCredentials(nil, shopDomain, creds.ClientID, creds.ClientSecret)
	if err != nil {
		logger.Error("invalid Shopify configuration", slog.Any("error", err))
		os.Exit(1)
	}
	// Exchange once at start-up, so missing scopes or bad credentials fail
	// the pod immediately instead of on the first order.
	if _, err := tokens.Token(ctx); err != nil {
		logger.Error("Shopify token exchange failed", slog.Any("error", err))
		os.Exit(1)
	}
	logger.Info("Shopify app scopes granted", slog.String("scopes", tokens.Scopes()))
	shopifyClient := shopify.NewClient(nil, shopDomain, tokens)

	orderStore := store.NewOrderStore(pool)

	since := time.Now().Add(-time.Duration(lookbackHours)*time.Hour - overlapWindow)
	// Backfill (shop_docs ADR-0021): until a full-history run has completed
	// for the shop with no failed order, every run fetches the whole history
	// (back to backfillFrom; how far Shopify returns depends on the app's
	// read_all_orders grant). It happens on the scheduled runs, with no
	// one-off Job to remove, and a partly failed backfill is retried whole.
	backfilled, err := store.Backfilled(ctx, pool, shopDomain)
	if err != nil {
		logger.Error("reading backfill state failed", slog.Any("error", err))
		os.Exit(1)
	}
	if !backfilled {
		since = backfillFrom
		logger.Info("backfilling the store's whole history")
	}
	started := time.Now()
	logger.Info("reconciliation starting", slog.Time("since", since))

	orders, err := shopifyClient.OrdersUpdatedSince(ctx, since)
	if err != nil {
		logger.Error("failed to fetch orders for reconciliation", slog.Any("error", err))
		os.Exit(1)
	}

	var succeeded, failed int
	for _, o := range orders {
		attrs, err := normalize.FromShopifyOrder(o)
		if err != nil {
			logger.Error("reconciliation: normalize failed", slog.String("order_id", o.ID), slog.Any("error", err))
			failed++
			continue
		}
		detail, err := normalize.LineDetail(o)
		if err != nil {
			logger.Error("reconciliation: line detail failed", slog.String("order_id", o.ID), slog.Any("error", err))
			failed++
			continue
		}
		if err := orderStore.UpsertOrder(ctx, tenantID, attrs, detail, "reconciliation"); err != nil {
			logger.Error("reconciliation: upsert failed", slog.String("order_id", o.ID), slog.Any("error", err))
			failed++
			continue
		}
		succeeded++
	}

	logger.Info("reconciliation complete",
		slog.Int("orders_seen", len(orders)),
		slog.Int("succeeded", succeeded),
		slog.Int("failed", failed),
	)
	if failed > 0 {
		os.Exit(1)
	}
	if !backfilled {
		if err := store.MarkBackfilled(ctx, pool, shopDomain, started); err != nil {
			logger.Error("recording the backfill failed", slog.Any("error", err))
			os.Exit(1)
		}
		logger.Info("backfill complete", slog.Int("orders", succeeded))
	}
}
