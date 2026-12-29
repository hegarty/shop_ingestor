// Package secrets reads tenant credentials from AWS Secrets Manager — the
// sole authoritative store for this platform's secrets. See
// shop_docs/docs/security.md.
package secrets

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// ShopifyCredentials is the JSON shape stored at
// commerce-intel/shopify/<tenant>/ingestor: the client ID and secret of the
// ingestor's own Shopify app (read_orders and read_products, plus protected customer
// data access), set out of band. The client secret is also the key Shopify
// signs the app's webhooks with.
type ShopifyCredentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

// SecretID is where a tenant's ingestor app credentials are stored.
func SecretID(tenantID string) string {
	return fmt.Sprintf("commerce-intel/shopify/%s/ingestor", tenantID)
}

// Resolver fetches per-tenant Shopify credentials from Secrets Manager.
type Resolver struct {
	client *secretsmanager.Client
}

func NewResolver(client *secretsmanager.Client) *Resolver {
	return &Resolver{client: client}
}

// ShopifyCredentials returns a tenant's app credentials. Both fields must
// be set.
func (r *Resolver) ShopifyCredentials(ctx context.Context, tenantID string) (ShopifyCredentials, error) {
	secretID := SecretID(tenantID)
	out, err := r.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(secretID),
	})
	if err != nil {
		return ShopifyCredentials{}, fmt.Errorf("secrets: get %s: %w", secretID, err)
	}
	return decodeCredentials(secretID, aws.ToString(out.SecretString))
}

func decodeCredentials(secretID, raw string) (ShopifyCredentials, error) {
	var creds ShopifyCredentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		// Never include the payload: it is a secret.
		return ShopifyCredentials{}, fmt.Errorf("secrets: %s is not valid JSON", secretID)
	}
	if creds.ClientID == "" || creds.ClientSecret == "" {
		return ShopifyCredentials{}, fmt.Errorf("secrets: %s needs both client_id and client_secret", secretID)
	}
	return creds, nil
}

// WebhookSecret implements webhook.SecretResolver: Shopify signs an app's
// webhooks with the app's client secret.
func (r *Resolver) WebhookSecret(ctx context.Context, tenantID string) (string, error) {
	creds, err := r.ShopifyCredentials(ctx, tenantID)
	if err != nil {
		return "", err
	}
	return creds.ClientSecret, nil
}
