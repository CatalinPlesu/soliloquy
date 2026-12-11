-- The summary written when an idle thread is closed automatically, as
-- Markdown. Empty for every other thread.

ALTER TABLE threads ADD COLUMN summary TEXT NOT NULL DEFAULT '';
