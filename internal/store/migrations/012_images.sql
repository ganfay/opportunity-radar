-- 012_images: the main picture of a post (poster, photo), for the web board (2026-12-22).
-- The bytes live in the database: one file to back up and move. They are always our own
-- small re-encoded JPEG, never the original file.
CREATE TABLE raw_images (
    raw_item_id INTEGER PRIMARY KEY REFERENCES raw_items (id) ON DELETE CASCADE,
    key         TEXT    NOT NULL,           -- id of the file in the source: another file = download again
    data        BLOB,                       -- JPEG; NULL = not downloaded (yet)
    width       INTEGER NOT NULL DEFAULT 0,
    height      INTEGER NOT NULL DEFAULT 0,
    attempts    INTEGER NOT NULL DEFAULT 0, -- failed downloads: we stop after a few
    updated_at  TEXT    NOT NULL
);
