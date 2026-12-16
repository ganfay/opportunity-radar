package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ganfay/opportunity-radar/internal/opps"
	"github.com/ganfay/opportunity-radar/internal/store"
)

// The model is Python (ml/, uv). Go only runs its scripts and reads what they write.

// mlDir: RADAR_ML_DIR, or ml/ next to the radar binary (the repo root).
func mlDir() string {
	if d := os.Getenv("RADAR_ML_DIR"); d != "" {
		return d
	}
	exe, err := os.Executable()
	if err != nil {
		return "ml"
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), "ml")
}

// uvPath: uv from PATH, or the default user install (systemd and Antigravity may not have ~/.local/bin in PATH).
func uvPath() string {
	if p, err := exec.LookPath("uv"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "bin", "uv")
	}
	return "uv"
}

// runML runs one script from ml/ with the same DB as this process.
func runML(ctx context.Context, dbPath, script string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	dir := mlDir()
	cmd := exec.CommandContext(ctx, uvPath(), append([]string{"run", "--project", dir, "--frozen", "--quiet", "python",
		filepath.Join(dir, script)}, args...)...)
	cmd.Dir = dir
	// own process group: on timeout kill uv AND its python child, so no script keeps
	// writing scores after the digest was built
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = append(os.Environ(), "RADAR_DB="+dbPath, "PYTHONWARNINGS=ignore")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ml/%s: %w", script, err)
	}
	return nil
}

func mlCmd(ctx context.Context, dbPath, sub string) error {
	switch sub {
	case "train":
		return runML(ctx, dbPath, "train.py")
	case "score":
		return runML(ctx, dbPath, "score.py")
	case "eval":
		return runML(ctx, dbPath, "evaluate.py")
	}
	return usage()
}

type mlMetrics struct {
	N         int      `json:"n"`
	Positives int      `json:"positives"`
	Shown     int      `json:"shown"`
	Recall    *float64 `json:"recall"`
	Precision *float64 `json:"precision"`
	Accuracy  float64  `json:"accuracy"`
	PRAUC     *float64 `json:"pr_auc"`
	Missed    int      `json:"missed"`
}

type mlRunMetrics struct {
	Model    mlMetrics            `json:"model"`
	Baseline map[string]mlMetrics `json:"baseline"`
}

func f2(p *float64) string {
	if p == nil {
		return "–"
	}
	return fmt.Sprintf("%.2f", *p)
}

func runWhen(at string) string {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return at
	}
	return t.Local().Format("02.01 15:04")
}

// tgML is /ml: how good the model is, and whether it gets better.
func tgML(ctx context.Context, svc *opps.Service) string {
	runs, err := svc.MLRuns(ctx, 200)
	if err != nil {
		return "⚠️ " + html.EscapeString(shortErr(err))
	}
	c, _ := svc.LabelCounts(ctx)
	if len(runs) == 0 {
		return fmt.Sprintf("🧠 Моделі ще нема. Міток: %d (👍 %d · 👎 %d). Потрібно 30+, по 8+ кожного: /label", c.Items, c.Positive, c.Negative)
	}
	last := runs[0]
	var m mlRunMetrics
	_ = json.Unmarshal(last.Metrics, &m)
	var b strings.Builder
	fmt.Fprintf(&b, "🧠 <b>Модель</b> %s · навчена %s\nМіток: %d (👍 %d · 👎 %d · 🤷 %d)\n\n",
		last.Version, runWhen(last.At), c.Items, c.Positive, c.Negative, c.Unsure)
	fmt.Fprintf(&b, "<b>Перевірка на картках, яких ні модель, ні поріг не бачили</b> (%d):\n", m.Model.N)
	fmt.Fprintf(&b, "модель: recall <b>%s</b> · precision <b>%s</b> · PR-AUC %s · пропустила б <b>%d</b>, показала б %d з %d\n",
		f2(m.Model.Recall), f2(m.Model.Precision), f2(m.Model.PRAUC), m.Model.Missed, m.Model.Shown, m.Model.N)
	if r, ok := m.Baseline["hide_fit_lt_15"]; ok {
		fmt.Fprintf(&b, "правило «ховати fit &lt; 15»: recall %s · precision %s · PR-AUC %s · пропустило б %d, показало б %d з %d\n",
			f2(r.Recall), f2(r.Precision), f2(r.PRAUC), r.Missed, r.Shown, r.N)
	}
	if old, ok := m.Baseline["digest_fit_ge_40"]; ok {
		fmt.Fprintf(&b, "<i>старий дайджест (fit ≥ 40): recall %s · precision %s · пропустив %d</i>\n",
			f2(old.Recall), f2(old.Precision), old.Missed)
	}
	if last.UsesModel() {
		fmt.Fprintf(&b, "\n✅ Модель краща за правило: фільтрує вона (показую, якщо p ≥ %.0f%%)\n", last.Threshold*100)
	} else {
		b.WriteString("\n⏳ Модель ще не краща за правило: ховає правило fit &lt; 15, модель лише сортує. Перемкнеться сама, коли обжене.\n")
	}
	if len(runs) > 1 {
		first := runs[len(runs)-1]
		var fm mlRunMetrics
		_ = json.Unmarshal(first.Metrics, &fm)
		fmt.Fprintf(&b, "\n📈 Від першої моделі (%s, %d міток): precision %s → %s, PR-AUC %s → %s\n",
			runWhen(first.At), first.Labels, f2(fm.Model.Precision), f2(m.Model.Precision), f2(fm.Model.PRAUC), f2(m.Model.PRAUC))
	}
	b.WriteString("\n<i>recall — з того, що ти хотів, скільки показано (ціль 1.00). precision — з показаного, скільки тобі цікаве (має рости). Модель перенавчається щоночі на твоїх 👍/👎.</i>")
	return b.String()
}

// sendMLChart renders ml/report.py and sends it with the /ml summary. Never blocks the digest.
func (b *bot) sendMLChart(ctx context.Context, st *store.Store) {
	dir, err := os.MkdirTemp("", "radar-ml-")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "radar-ml.png")
	if err := runML(ctx, st.Path(), "report.py", "--out", out); err != nil {
		fmt.Fprintln(os.Stderr, "ml chart:", err)
		return
	}
	png, err := os.ReadFile(out)
	if err != nil {
		return // no runs yet: report.py saved nothing
	}
	caption := tgML(ctx, b.svc)
	if r := []rune(caption); len(r) > 1000 {
		caption = string(r[:1000])
	}
	if err := b.tg.SendPhoto(ctx, b.chatID, png, caption, true); err != nil {
		// a cut caption may break HTML: retry with a plain one
		if err := b.tg.SendPhoto(ctx, b.chatID, png, "🧠 Модель за тиждень · /ml", true); err != nil {
			fmt.Fprintln(os.Stderr, "ml chart:", err)
		}
	}
}

// scoreBeforeDigest gives cards created today a score. A failure never blocks
// the digest: unscored cards fall back to Gemini's fit.
func scoreBeforeDigest(ctx context.Context, st *store.Store) {
	if err := runML(ctx, st.Path(), "score.py"); err != nil {
		fmt.Fprintln(os.Stderr, "digest:", err)
	}
}
