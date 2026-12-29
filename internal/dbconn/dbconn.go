// Package dbconn opens the ingestor's Postgres pool. In the cluster the
// credentials come from the RDS module's Secrets Manager secret
// (DATABASE_SECRET_ID, readable by the shop-ingestor Pod Identity role), so
// no password is ever placed in a manifest or an environment variable.
// Locally, DATABASE_HOST/PORT/NAME/USER/PASSWORD are used instead.
package dbconn

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hegarty/shop_platform/config"
	"github.com/hegarty/shop_platform/db"
)

// SecretGetter is the one Secrets Manager call this package makes.
type SecretGetter interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// Settings says where the database credentials come from.
type Settings struct {
	SecretID string // DATABASE_SECRET_ID; when set, everything else is ignored
	local    db.Config
	password string
}

// Load reads DATABASE_SECRET_ID, or, when it is unset, the local
// DATABASE_* variables (recording an error on l for any missing one).
func Load(l *config.Loader) Settings {
	s := Settings{SecretID: l.StringDefault("DATABASE_SECRET_ID", "")}
	if s.SecretID == "" {
		s.local = db.Config{
			Host: l.String("DATABASE_HOST"), Port: l.IntDefault("DATABASE_PORT", 5432),
			Database: l.String("DATABASE_NAME"), User: l.String("DATABASE_USER"),
		}
		s.password = l.String("DATABASE_PASSWORD")
	}
	return s
}

// NeedsAWS reports whether Connect reads Secrets Manager.
func (s Settings) NeedsAWS() bool { return s.SecretID != "" }

// rdsSecret is the rds-postgres module's secret shape (the same secret
// shop_product_portfolio reads).
type rdsSecret struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	DBName   string `json:"dbname"`
}

// Connect opens the pool. sm is only used, and may only be nil, when no
// DATABASE_SECRET_ID is set.
func (s Settings) Connect(ctx context.Context, sm SecretGetter) (*pgxpool.Pool, error) {
	if s.SecretID == "" {
		return db.Connect(ctx, s.local, s.password)
	}
	cfg, password, err := resolve(ctx, sm, s.SecretID)
	if err != nil {
		return nil, err
	}
	return db.Connect(ctx, cfg, password)
}

func resolve(ctx context.Context, sm SecretGetter, id string) (db.Config, string, error) {
	if sm == nil {
		return db.Config{}, "", fmt.Errorf("dbconn: DATABASE_SECRET_ID is set but no Secrets Manager client was given")
	}
	out, err := sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(id)})
	if err != nil {
		return db.Config{}, "", fmt.Errorf("dbconn: get %s: %w", id, err)
	}
	var r rdsSecret
	// Never include the payload in an error: it holds the password.
	if err := json.Unmarshal([]byte(aws.ToString(out.SecretString)), &r); err != nil {
		return db.Config{}, "", fmt.Errorf("dbconn: %s is not valid JSON", id)
	}
	if r.Host == "" || r.Username == "" || r.Password == "" || r.DBName == "" {
		return db.Config{}, "", fmt.Errorf("dbconn: %s needs host, username, password and dbname", id)
	}
	if r.Port == 0 {
		r.Port = 5432
	}
	return db.Config{Host: r.Host, Port: r.Port, Database: r.DBName, User: r.Username}, r.Password, nil
}
