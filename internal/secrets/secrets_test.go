package secrets

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRejectsWidePermissions(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.env")
	os.WriteFile(p, []byte("A=1\n"), 0o644)
	os.Chmod(p, 0o644) // umask may have narrowed it
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("want permission error, got %v", err)
	}
}

func TestSecretNeverPrints(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.env")
	if err := Init(p); err != nil {
		t.Fatal(err)
	}
	if err := Init(p); err == nil {
		t.Fatal("Init must not overwrite")
	}
	os.WriteFile(p, []byte("SLACK_XOXC=\"xoxc-very-secret\"\nSLACK_D_COOKIE=\n"), 0o600)
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.Get("SLACK_XOXC")
	if err != nil || tok.Value() != "xoxc-very-secret" {
		t.Fatalf("get: %v", err)
	}
	j, _ := json.Marshal(struct{ T Secret }{tok})
	for _, out := range []string{fmt.Sprint(tok), fmt.Sprintf("%v %+v %#v", tok, tok, tok), string(j)} {
		if strings.Contains(out, "secret") {
			t.Fatalf("leak: %s", out)
		}
	}
	if _, err := s.Get("SLACK_D_COOKIE"); err == nil {
		t.Fatal("empty value must be ErrMissing")
	}
}

func TestExportSettingsOnlyRadarKeysAndEnvWins(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.env")
	os.WriteFile(p, []byte("RADAR_X_TEST=file\nRADAR_Y_TEST=file\nTG_BOT_TOKEN=secret\n"), 0o600)
	t.Setenv("RADAR_Y_TEST", "env")
	os.Unsetenv("RADAR_X_TEST")
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TG_BOT_TOKEN", "") // restore after test
	os.Unsetenv("TG_BOT_TOKEN")
	s.ExportSettings()
	defer os.Unsetenv("RADAR_X_TEST")
	if os.Getenv("RADAR_X_TEST") != "file" || os.Getenv("RADAR_Y_TEST") != "env" {
		t.Fatalf("settings: X=%q Y=%q", os.Getenv("RADAR_X_TEST"), os.Getenv("RADAR_Y_TEST"))
	}
	if _, set := os.LookupEnv("TG_BOT_TOKEN"); set {
		t.Fatal("a secret must never be exported to the environment")
	}
}

// The template written by `radar secrets init` and .env.example list the same keys.
func TestTemplateMatchesEnvExample(t *testing.T) {
	data, err := os.ReadFile("../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	keys := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, l := range strings.Split(s, "\n") {
			l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "#"))
			if k, _, ok := strings.Cut(l, "="); ok && k == strings.ToUpper(k) && !strings.Contains(k, " ") {
				out[strings.TrimSpace(k)] = true
			}
		}
		return out
	}
	a, b := keys(template), keys(string(data))
	for k := range a {
		if !b[k] {
			t.Errorf("%s is in the template but not in .env.example", k)
		}
	}
	for k := range b {
		if !a[k] {
			t.Errorf("%s is in .env.example but not in the template", k)
		}
	}
}
