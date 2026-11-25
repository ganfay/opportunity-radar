package slack

import "os"

func mkTemp() (string, error) { return os.MkdirTemp("", "radar-slack-test") }

func writeFile(p, s string) { os.WriteFile(p, []byte(s), 0o600) }
