package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ganfay/opportunity-radar/internal/collector"
)

// WantedImage is a picture to download for a stored item.
type WantedImage struct {
	RawItemID int64
	Image     collector.Image
}

// WantedImages returns the pictures of these items that are not stored yet. Items the
// store does not know are skipped, and so are files marked with MarkBadImage.
func (s *Store) WantedImages(ctx context.Context, source string, items []collector.Item) ([]WantedImage, error) {
	var out []WantedImage
	for _, it := range items {
		if it.Image == nil {
			continue
		}
		var id int64
		var wanted bool
		err := s.db.QueryRowContext(ctx, `SELECT r.id, i.raw_item_id IS NULL OR ((i.data IS NULL OR i.key <> ?3) AND i.bad_key <> ?3)
			FROM raw_items r LEFT JOIN raw_images i ON i.raw_item_id = r.id
			WHERE r.source = ?1 AND r.external_id = ?2`, source, it.ExternalID, it.Image.Key).Scan(&id, &wanted)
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

// SaveImage stores the picture of an item, instead of the one it had.
func (s *Store) SaveImage(ctx context.Context, rawItemID int64, key string, data []byte, w, h int) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO raw_images (raw_item_id, key, data, width, height, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (raw_item_id) DO UPDATE SET key = excluded.key, data = excluded.data, width = excluded.width,
			height = excluded.height, updated_at = excluded.updated_at`, rawItemID, key, data, w, h, now())
	return err
}

// MarkBadImage remembers a file that will never work (deleted, not a picture). The picture
// the item already has stays.
func (s *Store) MarkBadImage(ctx context.Context, rawItemID int64, key string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO raw_images (raw_item_id, bad_key, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (raw_item_id) DO UPDATE SET bad_key = excluded.bad_key, updated_at = excluded.updated_at`, rawItemID, key, now())
	return err
}

// DropRemovedImages deletes the pictures of items that no longer have one in the source.
func (s *Store) DropRemovedImages(ctx context.Context, source string, items []collector.Item) error {
	for _, it := range items {
		if it.Image != nil {
			continue
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM raw_images WHERE raw_item_id =
			(SELECT id FROM raw_items WHERE source = ? AND external_id = ?)`, source, it.ExternalID); err != nil {
			return err
		}
	}
	return nil
}
