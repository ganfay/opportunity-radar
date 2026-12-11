// Package google is a minimal OAuth 2.0 client (desktop "installed app" flow)
// for the student's KSE Google account. Stdlib only.
//
// Files (both 0600, outside git, next to secrets.env):
//
//	google-client.json  OAuth client downloaded from Cloud Console (Desktop app)
//	google-token.json   refresh token, written by "radar google login"
package google

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Scopes: read mail, and (later) put deadlines into the calendar. Nothing can be sent or deleted.
var Scopes = []string{
	"https://www.googleapis.com/auth/gmail.readonly",
	"https://www.googleapis.com/auth/calendar.events",
}

const (
	authURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenURL = "https://oauth2.googleapis.com/token"
)

type clientFile struct {
	Installed struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	} `json:"installed"`
}

type tokenFile struct {
	RefreshToken string `json:"refresh_token"`
	Email        string `json:"email,omitempty"`
}

// Client makes authorized calls to Google APIs.
type Client struct {
	Dir          string // folder with google-client.json and google-token.json
	Domain       string // only an account of this domain may log in ("" = any); RADAR_GOOGLE_DOMAIN
	HTTP         *http.Client
	clientID     string
	clientSecret string
	refresh      string
	mu           sync.Mutex
	access       string
	expires      time.Time
}

func readPrivate(path string, v any) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s: permissions must be 0600", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// New loads the client and, if present, the refresh token.
func New(dir string) (*Client, error) {
	var cf clientFile
	if err := readPrivate(filepath.Join(dir, "google-client.json"), &cf); err != nil {
		return nil, fmt.Errorf("google client: %w", err)
	}
	if cf.Installed.ClientID == "" {
		return nil, fmt.Errorf("google-client.json: not a Desktop app client")
	}
	c := &Client{Dir: dir, HTTP: &http.Client{Timeout: 60 * time.Second},
		clientID: cf.Installed.ClientID, clientSecret: cf.Installed.ClientSecret,
		Domain: strings.ToLower(strings.TrimSpace(os.Getenv("RADAR_GOOGLE_DOMAIN")))}
	var tf tokenFile
	if err := readPrivate(filepath.Join(dir, "google-token.json"), &tf); err == nil {
		c.refresh = tf.RefreshToken
	}
	return c, nil
}

// LoggedIn reports whether a refresh token exists.
func (c *Client) LoggedIn() bool { return c.refresh != "" }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// Login runs the browser consent flow on a loopback port and saves the refresh token.
// It refuses any account outside Domain (when set).
func (c *Client) Login(ctx context.Context) (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/", ln.Addr().(*net.TCPAddr).Port)
	rnd := make([]byte, 48)
	_, _ = rand.Read(rnd)
	verifier, state := b64(rnd[:32]), b64(rnd[32:])
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id": {c.clientID}, "redirect_uri": {redirect}, "response_type": {"code"},
		"scope": {strings.Join(Scopes, " ")}, "access_type": {"offline"}, "prompt": {"consent select_account"},
		"state": {state}, "code_challenge": {b64(sum[:])}, "code_challenge_method": {"S256"},
	}
	if c.Domain != "" {
		q.Set("hd", c.Domain)
	}
	link := authURL + "?" + q.Encode()
	fmt.Println("Open in the browser and sign in:\n" + link)
	_ = exec.Command("xdg-open", link).Start()

	codeCh, errCh := make(chan string, 1), make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != state {
			http.Error(w, "wrong state", http.StatusBadRequest)
			return
		}
		if e := r.URL.Query().Get("error"); e != "" {
			fmt.Fprintln(w, "Помилка: "+e+". Можна закрити вкладку.")
			errCh <- fmt.Errorf("google: %s", e)
			return
		}
		fmt.Fprintln(w, "Готово, радар підключено. Можна закрити вкладку.")
		codeCh <- r.URL.Query().Get("code")
	})}
	go srv.Serve(ln)
	defer srv.Close()
	var code string
	select {
	case code = <-codeCh:
	case err := <-errCh:
		return "", err
	case <-time.After(15 * time.Minute):
		return "", fmt.Errorf("google login: no answer in 15 minutes")
	case <-ctx.Done():
		return "", ctx.Err()
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := c.post(ctx, url.Values{"code": {code}, "grant_type": {"authorization_code"},
		"redirect_uri": {redirect}, "code_verifier": {verifier}}, &tok); err != nil {
		return "", err
	}
	if tok.RefreshToken == "" {
		return "", fmt.Errorf("google login: no refresh token (remove the app at myaccount.google.com/permissions and retry)")
	}
	c.refresh, c.access, c.expires = tok.RefreshToken, tok.AccessToken, time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second)
	var prof struct {
		Email string `json:"emailAddress"`
	}
	if err := c.Get(ctx, "https://gmail.googleapis.com/gmail/v1/users/me/profile", &prof); err != nil {
		return "", err
	}
	if c.Domain != "" && !strings.HasSuffix(strings.ToLower(prof.Email), "@"+c.Domain) {
		return "", fmt.Errorf("wrong account (%s): an @%s account is required", prof.Email, c.Domain)
	}
	data, _ := json.Marshal(tokenFile{RefreshToken: tok.RefreshToken, Email: prof.Email})
	if err := os.WriteFile(filepath.Join(c.Dir, "google-token.json"), data, 0o600); err != nil {
		return "", err
	}
	return prof.Email, nil
}

func (c *Client) post(ctx context.Context, form url.Values, out any) error {
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("google token: network error")
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Error == "invalid_grant" {
			return fmt.Errorf("google: login expired, run: radar google login")
		}
		return fmt.Errorf("google token: HTTP %d %s", res.StatusCode, e.Error)
	}
	return json.Unmarshal(body, out)
}

func (c *Client) token(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access != "" && time.Until(c.expires) > time.Minute {
		return c.access, nil
	}
	if c.refresh == "" {
		return "", fmt.Errorf("google: not logged in, run: radar google login")
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := c.post(ctx, url.Values{"refresh_token": {c.refresh}, "grant_type": {"refresh_token"}}, &tok); err != nil {
		return "", err
	}
	c.access, c.expires = tok.AccessToken, time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second)
	return c.access, nil
}

// Get calls a Google API and decodes JSON. Errors never contain the token.
func (c *Client) Get(ctx context.Context, rawURL string, out any) error {
	return c.Do(ctx, http.MethodGet, rawURL, nil, out)
}

// Do sends an API request with an optional JSON body; out may be nil.
func (c *Client) Do(ctx context.Context, method, rawURL string, in, out any) error {
	tok, err := c.token(ctx)
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(data))
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("google api: network error")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 20<<20))
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusNoContent || (method == http.MethodDelete && res.StatusCode == http.StatusGone) {
		return nil
	}
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return fmt.Errorf("google api: HTTP %d %s", res.StatusCode, e.Error.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}
