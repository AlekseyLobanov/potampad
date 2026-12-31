package config

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistorySigningConfig(t *testing.T) {
	isolateEnv(t)
	t.Chdir(t.TempDir())
	cfg, err := Load("")
	if err != nil || cfg.HistorySigner() != nil {
		t.Fatal("unsigned installation defaults", err)
	}
	for _, config := range []string{
		"enabled = true", "private_key_file = 'missing.pem'", "enabled = true\nprivate_key_file = 'missing.pem'", "trusted_public_key_files = ['missing.pem']",
	} {
		if _, err := Load(writeConfig(t, "[history_signing]\n"+config)); err == nil {
			t.Fatal("accepted invalid signing configuration", config)
		}
	}
	private := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "signing.pem")
	if err = os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POTAMPAD_HISTORY_SIGNING_ENABLED", "true")
	t.Setenv("POTAMPAD_HISTORY_SIGNING_PRIVATE_KEY_FILE", path)
	cfg, err = Load("")
	if err != nil || len(cfg.HistorySigner().PublicKeys()) != 1 {
		t.Fatal("enabled signing configuration", err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil || strings.Contains(string(raw), "signing.pem") || strings.Contains(string(raw), "private_key_file") || strings.Contains(string(raw), "HistorySigning") {
		t.Fatal("signing configuration leaked", err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if len(cfg.HistorySigner().PublicKeys()) != 1 {
		t.Fatal("key unexpectedly reread during operation")
	}
	if _, err := Load(""); err == nil {
		t.Fatal("restart silently disabled signing without private key")
	}
}
