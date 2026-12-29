package secrets

import (
	"strings"
	"testing"
)

// TestDecodeCredentials: the ingestor app's secret holds client_id and
// client_secret; anything else fails clearly, and errors never contain the
// payload.
func TestDecodeCredentials(t *testing.T) {
	if SecretID("devmoto") != "commerce-intel/shopify/devmoto/ingestor" {
		t.Errorf("secret path %q", SecretID("devmoto"))
	}
	c, err := decodeCredentials("s", `{"client_id":"abc","client_secret":"shh"}`)
	if err != nil || c.ClientID != "abc" || c.ClientSecret != "shh" {
		t.Fatalf("%+v, %v", c, err)
	}
	for raw, want := range map[string]string{
		`{"client_id":"abc"}`:       "needs both",
		`{"admin_api_token":"shh"}`: "needs both",
		`not json shh-secret`:       "not valid JSON",
	} {
		_, err := decodeCredentials("s", raw)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "shh") {
			t.Errorf("%q: %v", raw, err)
		}
	}
}
