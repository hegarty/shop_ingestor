package dbconn

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/hegarty/shop_platform/config"
)

type fakeSM struct {
	value string
	err   error
	asked string
}

func (f *fakeSM) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.asked = aws.ToString(in.SecretId)
	if f.err != nil {
		return nil, f.err
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(f.value)}, nil
}

// TestLoad_SecretOrLocal: with DATABASE_SECRET_ID set nothing else is
// required; without it every local variable is.
func TestLoad_SecretOrLocal(t *testing.T) {
	t.Setenv("DATABASE_SECRET_ID", "commerce-intel/db-credentials")
	l := config.NewLoader()
	if s := Load(l); l.Err() != nil || !s.NeedsAWS() {
		t.Fatalf("%+v, %v", s, l.Err())
	}

	t.Setenv("DATABASE_SECRET_ID", "")
	l = config.NewLoader()
	if s := Load(l); s.NeedsAWS() {
		t.Fatal("no secret ID should not need AWS")
	}
	if err := l.Err(); err == nil || !strings.Contains(err.Error(), "DATABASE_PASSWORD") {
		t.Errorf("missing local variables should be reported: %v", err)
	}
}

// TestResolve_ReadsTheRDSSecretWithoutLeakingIt: the RDS module's secret
// gives host, port, database, user and password; a malformed or partial
// secret fails without its contents in the error.
func TestResolve_ReadsTheRDSSecretWithoutLeakingIt(t *testing.T) {
	sm := &fakeSM{value: `{"username":"app","password":"hunter2","host":"db.internal","port":5433,"dbname":"commerce"}`}
	cfg, pw, err := resolve(t.Context(), sm, "commerce-intel/db-credentials")
	if err != nil || sm.asked != "commerce-intel/db-credentials" {
		t.Fatalf("%v, asked %q", err, sm.asked)
	}
	if cfg.Host != "db.internal" || cfg.Port != 5433 || cfg.Database != "commerce" || cfg.User != "app" || pw != "hunter2" {
		t.Errorf("%+v %q", cfg, pw)
	}
	if cfg, _, _ := resolve(t.Context(), &fakeSM{value: `{"username":"app","password":"p","host":"h","dbname":"d"}`}, "s"); cfg.Port != 5432 {
		t.Errorf("default port: %d", cfg.Port)
	}
	for _, v := range []string{`not json hunter2`, `{"username":"app","password":"hunter2"}`} {
		if _, _, err := resolve(t.Context(), &fakeSM{value: v}, "s"); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: %v", v, err)
		}
	}
	if _, _, err := resolve(t.Context(), &fakeSM{err: errors.New("AccessDenied")}, "s"); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Errorf("a denied read should fail: %v", err)
	}
	if _, _, err := resolve(t.Context(), nil, "s"); err == nil {
		t.Error("no client should fail")
	}
}
