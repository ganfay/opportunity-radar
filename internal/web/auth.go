package web

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	hashScheme  = "pbkdf2-sha256"
	hashIter    = 600_000 // OWASP advice for PBKDF2-HMAC-SHA256
	minPassword = 12
	maxPassword = 256

	cookieName  = "__Host-radar_session" // the prefix stops other subdomains from setting it
	sessionLife = 30 * 24 * time.Hour
	maxSessions = 50

	maxFails   = 5
	maxNetwork = 20 // per IPv6 /48: one customer can own thousands of /64s
	hashWait   = 3 * time.Second
	failWindow = 15 * time.Minute
	maxClients = 10_000 // remembered addresses, so a flood cannot eat the memory
)

// HashPassword makes the value of WEB_PASSWORD_HASH.
func HashPassword(password string) (string, error) {
	if len([]rune(password)) < minPassword || len(password) > maxPassword {
		return "", fmt.Errorf("password: at least %d characters, at most %d bytes", minPassword, maxPassword)
	}
	salt := make([]byte, 16)
	rand.Read(salt) // never fails (crypto/rand docs)
	key, err := pbkdf2.Key(sha256.New, password, salt, hashIter, sha256.Size)
	if err != nil {
		return "", err
	}
	b64 := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("%s:%d:%s:%s", hashScheme, hashIter, b64(salt), b64(key)), nil
}

type passwordHash struct {
	iter      int
	salt, key []byte
}

// parseHash errors never contain the value.
func parseHash(s string) (passwordHash, error) {
	bad := fmt.Errorf("password hash: wrong format, make a new one with: radar web passwd")
	p := strings.Split(s, ":")
	if len(p) != 4 || p[0] != hashScheme {
		return passwordHash{}, bad
	}
	iter, err := strconv.Atoi(p[1])
	if err != nil || iter < 100_000 || iter > 10_000_000 {
		return passwordHash{}, bad
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(p[2])
	key, err2 := base64.RawStdEncoding.DecodeString(p[3])
	if err1 != nil || err2 != nil || len(salt) < 16 || len(key) != sha256.Size {
		return passwordHash{}, bad
	}
	return passwordHash{iter, salt, key}, nil
}

func (h passwordHash) matches(password string) bool {
	if len(password) > maxPassword {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, password, h.salt, h.iter, len(h.key))
	return err == nil && subtle.ConstantTimeCompare(key, h.key) == 1
}

// sessions live in memory: a restart logs everyone out. Only token hashes are kept.
type sessions struct {
	mu  sync.Mutex
	exp map[[sha256.Size]byte]time.Time
	now func() time.Time
}

func (s *sessions) create() string {
	token := rand.Text() // 128+ random bits
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var oldest [sha256.Size]byte
	var oldestAt time.Time
	for k, e := range s.exp {
		if !e.After(now) {
			delete(s.exp, k)
		} else if oldestAt.IsZero() || e.Before(oldestAt) {
			oldest, oldestAt = k, e
		}
	}
	if len(s.exp) >= maxSessions {
		delete(s.exp, oldest)
	}
	s.exp[sha256.Sum256([]byte(token))] = now.Add(sessionLife)
	return token
}

func (s *sessions) valid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.exp[sha256.Sum256([]byte(token))]
	return ok && e.After(s.now())
}

func (s *sessions) drop(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.exp, sha256.Sum256([]byte(token)))
}

// limiter counts login attempts per address in failWindow.
type limiter struct {
	mu    sync.Mutex
	tries map[string][]time.Time
	now   func() time.Time
}

// take counts the attempt before the password is checked, so parallel requests cannot
// slip through. A successful login clears the count.
func (l *limiter) take(client string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	since := l.now().Add(-failWindow)
	recent := func(ts []time.Time) []time.Time {
		for len(ts) > 0 && !ts[0].After(since) {
			ts = ts[1:]
		}
		return ts
	}
	if _, known := l.tries[client]; !known && len(l.tries) >= maxClients {
		for k, ts := range l.tries {
			if len(recent(ts)) == 0 {
				delete(l.tries, k)
			}
		}
		for k := range l.tries { // still full: forget anyone, or a flood would lock the owner out
			if len(l.tries) < maxClients {
				break
			}
			delete(l.tries, k)
		}
	}
	ts := recent(l.tries[client])
	if len(ts) >= limit {
		l.tries[client] = ts
		return false
	}
	l.tries[client] = append(ts, l.now())
	return true
}

// giveBack undoes the last take: the password was not checked after all.
func (l *limiter) giveBack(client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ts := l.tries[client]; len(ts) > 0 {
		l.tries[client] = ts[:len(ts)-1]
	}
}

func (l *limiter) clear(client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.tries, client)
}

// clientKey is the address the login limit counts by. Behind our own proxy every request
// comes from the proxy, so the address it added (the last X-Forwarded-For entry) is used;
// earlier entries are written by the client and must not be trusted.
// One IPv6 user owns at least a /64, so it counts as one client; network is its /48 ("" for IPv4).
func clientKey(r *http.Request, trustProxy bool) (client, network string) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if trustProxy {
		if v := r.Header.Values("X-Forwarded-For"); len(v) > 0 {
			parts := strings.Split(v[len(v)-1], ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				host = last
			}
		}
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown", ""
	}
	a = a.Unmap().WithZone("")
	if a.Is6() {
		p, _ := a.Prefix(64)
		n, _ := a.Prefix(48)
		return p.String(), n.String()
	}
	return a.String(), ""
}
