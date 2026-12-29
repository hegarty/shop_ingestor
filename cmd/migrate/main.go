// Command migrate applies or rolls back shop_ingestor's schema migrations.
// Never run this against production from a local machine — see
// shop_docs/docs/local-development.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/hegarty/shop_platform/config"
	"github.com/hegarty/shop_platform/db"

	"github.com/hegarty/shop_ingestor/internal/dbconn"
	"github.com/hegarty/shop_ingestor/migrations"
)

func main() {
	direction := flag.String("direction", "up", "up | down")
	steps := flag.Int("steps", 1, "number of migrations to roll back (down only)")
	flag.Parse()

	l := config.NewLoader()
	dbSettings := dbconn.Load(l)
	awsRegion := l.StringDefault("AWS_REGION", "us-east-1")
	if err := l.Err(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	ctx := context.Background()
	var sm dbconn.SecretGetter
	if dbSettings.NeedsAWS() {
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(awsRegion))
		if err != nil {
			fmt.Fprintln(os.Stderr, "aws config:", err)
			os.Exit(1)
		}
		sm = secretsmanager.NewFromConfig(awsCfg)
	}
	pool, err := dbSettings.Connect(ctx, sm)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect:", err)
		os.Exit(1)
	}
	defer pool.Close()

	loaded, err := db.LoadMigrations(migrations.FS)
	if err != nil {
		fmt.Fprintln(os.Stderr, "load migrations:", err)
		os.Exit(1)
	}

	switch *direction {
	case "up":
		err = db.MigrateTable(ctx, pool, loaded, migrations.Table)
	case "down":
		err = db.RollbackTable(ctx, pool, loaded, *steps, migrations.Table)
	default:
		fmt.Fprintf(os.Stderr, "unknown direction %q\n", *direction)
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
	fmt.Println("migrations applied successfully")
}
