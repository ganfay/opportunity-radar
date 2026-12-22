package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ganfay/opportunity-radar/internal/collector"
)

const maxImageAttempts = 3

// WantedImage is a picture to download for a stored item.
type WantedImage struct {
	RawItemID int64
	Image     collector.Image
}

// WantedImages returns the pictures of these items that are not stored yet. Items the
// store does not know are skipped, and so are pictures that failed too many times.
func (s *Store) WantedImages(ctx context.Context, source string, items []collector.Item) ([]WantedImage, error) {
	var out []WantedImage
	for _, it := range items {
		if it.Image == nil {
			continue
		}
		var id int64
		var wanted bool
		err := s.db.QueryRowContext(ctx, `SELECT r.id, i.raw_item_id IS NULL OR (i.data IS NULL AND i.key <> ?3)
				OR ((i.data IS NULL OR i.key <> ?3) AND i.attempts < ?4)
			FROM raw_items r LEFT JOIN raw_images i ON i.raw_item_id = r.id
			WHERE r.source = ?1 AND r.external_id = ?2`, source, it.ExternalID, it.Image.Key, maxImageAttempts).Scan(&id, &wanted)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if wanted {
			out = append(out, WantedImage{id, *it.Image})
		}
	}
	return out, nil
}

// SaveImage stores a picture; data nil records a failed attempt. A failed replacement keeps
// the picture the item already has.
func (s *Store) SaveImage(ctx context.Context, rawItemID int64, key string, data []byte, w, h int) error {
	if data == nil {
		_, err := s.db.ExecContext(ctx, `INSERT INTO raw_images (raw_item_id, key, attempts, updated_at) VALUES (?, ?, 1, ?)
			ON CONFLICT (raw_item_id) DO UPDATE SET
				attempts = CASE WHEN data IS NULL AND key <> excluded.key THEN 1 ELSE attempts + 1 END,
				key = CASE WHEN data IS NULL THEN excluded.key ELSE key END, updated_at = excluded.updated_at`, rawItemID, key, now())
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO raw_images (raw_item_id, key, data, width, height, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (raw_item_id) DO UPDATE SET key = excluded.key, data = excluded.data, width = excluded.width,
			height = excluded.height, attempts = 0, updated_at = excluded.updated_at`, rawItemID, key, data, w, h, now())
	return err
}
