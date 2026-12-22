-- 012_images: the main picture of a post (poster, photo), for the web board (2026-12-22).
-- The bytes live in the database: one file to back up and move. They are always our own
-- small re-encoded JPEG, never the original file.
CREATE TABLE raw_images (
    raw_item_id INTEGER PRIMARY KEY REFERENCES raw_items (id) ON DELETE CASCADE,
    key         TEXT    NOT NULL DEFAULT '', -- id of the stored file in the source: another file = download again
    data        BLOB,                       -- JPEG; NULL = none
    bad_key     TEXT    NOT NULL DEFAULT '', -- the last file that is deleted or not a picture: never tried again
    width       INTEGER NOT NULL DEFAULT 0,
    height      INTEGER NOT NULL DEFAULT 0,
    updated_at  TEXT    NOT NULL
);
