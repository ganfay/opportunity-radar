// Package secrets reads tokens from a 0600 file outside git.
//
// Rules: the file must not be readable by group/others, values never reach
// logs (Secret prints as ***), and nothing here ever writes a value.
package secrets

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Secret hides its value from fmt, %v, %+v, %#v and JSON.
type Secret struct{ v string }

func (s Secret) Value() string                { return s.v }
func (s Secret) IsZero() bool                 { return s.v == "" }
func (s Secret) String() string               { return "***" }
func (s Secret) GoString() string             { return "***" }
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"***"`), nil }

// DefaultPath is ~/.config/opportunity-radar/secrets.env (or $RADAR_SECRETS).
func DefaultPath() string {
	if p := os.Getenv("RADAR_SECRETS"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "opportunity-radar", "secrets.env")
}

var ErrMissing = errors.New("secret not set")

// Store is the parsed secrets file.
type Store struct {
	path string
	vals map[string]string
}

// Load reads KEY=value lines. It refuses a file with permissions wider than 0600.
func Load(path string) (*Store, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("secrets file %s: %w (create it with: radar secrets init)", path, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("secrets file %s has mode %04o; run: chmod 600 %s", path, perm, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s := &Store{path: path, vals: map[string]string{}}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("secrets file line %d: expected KEY=value", n) // no value in the error
		}
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		s.vals[strings.TrimSpace(k)] = v
	}
	return s, sc.Err()
}

// Get returns a secret or ErrMissing (the error names the key, never the value).
func (s *Store) Get(key string) (Secret, error) {
	v := s.vals[key]
	if v == "" {
		return Secret{}, fmt.Errorf("%s in %s: %w", key, s.path, ErrMissing)
	}
	return Secret{v}, nil
}

// ExportSettings copies non-secret settings (keys starting with RADAR_) into the
// process environment, so one private file configures everything. A variable
// already set in the environment wins. Secrets (SLACK_*, TG_*) are never exported.
func (s *Store) ExportSettings() {
	for k, v := range s.vals {
		if strings.HasPrefix(k, "RADAR_") && v != "" {
			if _, set := os.LookupEnv(k); !set {
				os.Setenv(k, v)
			}
		}
	}
}

// Keys reports which keys are set, for `radar secrets check`.
func (s *Store) Keys() map[string]bool {
	out := map[string]bool{}
	for k, v := range s.vals {
		out[k] = v != ""
	}
	return out
}

// template: the same keys as .env.example in the repo root (a test checks it).
const template = `# opportunity-radar config. Mode 0600, outside git. Never commit, never paste into chats.

# ---- secrets ----
# Slack (read-only browser session): token and the cookie named "d" from a logged-in tab
SLACK_XOXC=
SLACK_D_COOKIE=
# Telegram bot. Chat id = the only chat the bot listens to.
TG_BOT_TOKEN=
TG_CHAT_ID=
# Password hash for radar web; make it with: radar web passwd
WEB_PASSWORD_HASH=

# ---- settings (a real environment variable wins) ----
# Slack workspace (<name>.slack.com) and channels to watch, comma-separated
RADAR_SLACK_WORKSPACE=
RADAR_SLACK_CHANNELS=
# Public Notion site and its pages: Name=page-id, separated by ";"; ":rows" = the page is a database
RADAR_NOTION_SITE=
RADAR_NOTION_PAGES=
# Google account domain allowed to log in (empty = any account); mail is read only from this domain
RADAR_GOOGLE_DOMAIN=
# Optional
RADAR_GMAIL_QUERY=
RADAR_ADULT_FROM=
RADAR_DB=
RADAR_ML_DIR=
`

// Init creates an empty template with mode 0600 (dir 0700). It never overwrites.
func Init(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(template)
	return err
}
