package slack

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ganfay/opportunity-radar/internal/collector"
)

func TestFetchImage(t *testing.T) {
	stranger := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("another host was called, cookie %q", r.Header.Get("Cookie"))
	}))
	defer stranger.Close()
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "d=xoxd-COOKIE" {
			t.Error("no cookie for the file host")
		}
		if r.URL.Path == "/away" {
			http.Redirect(w, r, stranger.URL+"/login", http.StatusFound)
			return
		}
		switch r.URL.Path {
		case "/gone":
			http.NotFound(w, r)
			return
		case "/login-page":
			w.Header().Set("Content-Type", "text/html")
		default:
			w.Header().Set("Content-Type", "image/png")
		}
		w.Write([]byte("bytes"))
	}))
	defer files.Close()
	api, _ := fakeSlack(t, true)
	c := testCollector(api)
	c.Client.FileGap = 0
	c.Client.testFiles = files.URL

	data, err := c.FetchImage(t.Context(), collector.Image{Key: "F1", URL: files.URL + "/ok"})
	if err != nil || string(data) != "bytes" {
		t.Fatalf("%q %v", data, err)
	}
	if _, err := c.FetchImage(t.Context(), collector.Image{Key: "F2", URL: files.URL + "/away"}); err == nil {
		t.Error("a redirect must be an error")
	}
	if _, err := c.FetchImage(t.Context(), collector.Image{Key: "F2", URL: files.URL + "/gone"}); !errors.Is(err, collector.ErrImageGone) {
		t.Errorf("404: %v", err)
	}
	if _, err := c.FetchImage(t.Context(), collector.Image{Key: "F2", URL: files.URL + "/login-page"}); err == nil || errors.Is(err, collector.ErrImageGone) {
		t.Errorf("login page: %v, want an error that may pass", err)
	}
	c.Client.testFiles = ""
	for _, u := range []string{stranger.URL, "http://files.slack.com/x", "https://files.slack.com.evil.example/x",
		"https://evil.example@files.slack.com/x", "https://files.slack.com:8443/x", "file:///etc/passwd", ""} {
		_, err := c.FetchImage(t.Context(), collector.Image{Key: "F3", URL: u})
		if err == nil || !strings.Contains(err.Error(), "unexpected address") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestFirstPicture(t *testing.T) {
	m := Message{Files: []File{
		{ID: "F1", Mimetype: "application/pdf", Thumb960: "pdf-thumb"},
		{ID: "F2", Mimetype: "image/png", Thumb480: "small", Thumb720: "big"},
		{ID: "F3", Mimetype: "image/png", Thumb960: "second"},
	}}
	if p := firstPicture(m); p == nil || p.Key != "F2" || p.URL != "big" {
		t.Fatalf("%+v", p)
	}
	if p := firstPicture(Message{}); p != nil {
		t.Fatalf("%+v", p)
	}
}
