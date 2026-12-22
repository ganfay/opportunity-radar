// Package collector defines what every source (Notion, Slack, Moodle) returns.
// Collectors never call AI: they only fetch and flatten source data.
package collector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// Item is one unit of source content: a database row, a page section, a Slack message.
type Item struct {
	ExternalID string // stable id inside the source
	Kind       string // notion_row | notion_section | slack_message
	Parent     string // page or channel name
	URL        string
	Title      string
	Body       string
	Meta       map[string]any // structured fields; must be JSON-serializable
	Version    string         // source edit marker; not part of the hash
	Image      *Image         // main picture, if any; not part of the hash: the AI reads text only
}

// Image is a picture the source can download. The web board shows it.
type Image struct {
	Key string // stable id of the file in the source
	URL string
}

// ErrImageGone: the file was deleted; asking again is useless. Any other error may pass.
var ErrImageGone = errors.New("the file is gone")

// ImageFetcher is a collector that can download the pictures it found.
type ImageFetcher interface {
	FetchImage(ctx context.Context, img Image) ([]byte, error)
}

// Hash is the content fingerprint used for diffing. Version is excluded on purpose:
// an edit that changes nothing visible must not count as "changed".
func (it Item) Hash() string {
	meta, _ := json.Marshal(it.Meta) // map keys are sorted -> stable output
	h := sha256.New()
	for _, part := range []string{it.Kind, it.Title, it.URL, it.Body, string(meta)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Prior is what the store already knows; collectors use it to skip expensive refetches.
type Prior interface {
	Lookup(externalID string) (version, body string, ok bool)
}

// Result of one collector run.
type Result struct {
	Items []Item
	// Counts per sub-target (e.g. "Jobs for Students/rows"). A zero count is an alert:
	// silent breakage (expired token, changed page layout) is the main risk.
	Counts map[string]int
	// Warnings become alerts too (e.g. "channel not found").
	Warnings []string
	// Snapshot: the result is the full current state of the source, so items
	// missing from it are gone (Notion). Incremental sources (Slack: a time
	// window) set false and never mark anything gone.
	Snapshot bool
}

// Collector is one source.
type Collector interface {
	Name() string
	Collect(ctx context.Context, prior Prior) (Result, error)
}
