package pool

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadRuntimeConfigCompatibility(t *testing.T) {
	t.Setenv("CAPY_NO_REALTIME", "")
	file := filepath.Join(t.TempDir(), "config.json")
	defaults, err := loadRuntimeConfig(file)
	if err != nil || defaults.host != "127.0.0.1" || defaults.port != 8787 || defaults.timeout != 180*time.Second ||
		!defaults.realtime || !defaults.archive || !defaults.strictModel || !defaults.capabilityHint {
		t.Fatalf("unexpected defaults: %+v (%v)", defaults, err)
	}
	if err := os.WriteFile(file, []byte(`{"host":"localhost","port":0,"timeoutMs":1234.9,"realtime":false,"archive":false,"strictModel":false,"capabilityHint":0,"defaultModel":"custom"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadRuntimeConfig(file)
	if err != nil || cfg.host != "localhost" || cfg.port != 0 || cfg.timeout != 1234*time.Millisecond ||
		cfg.realtime || cfg.archive || cfg.strictModel || cfg.capabilityHint || cfg.modelOptions["defaultModel"] != "custom" {
		t.Fatalf("unexpected overrides: %+v (%v)", cfg, err)
	}
	for _, bad := range []string{`null`, `[]`, `{`, `{"port":65536}`, `{"port":1.5}`} {
		if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadRuntimeConfig(file); err == nil {
			t.Errorf("accepted invalid config %s", bad)
		}
	}
}
