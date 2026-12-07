-- Free-text "about" on member profiles.
--
-- Only the Markdown source is stored. Rendered HTML is not, because the
-- renderer's output changes over time (heading rules, the sanitizer policy) and
-- a stored copy would go stale; the profile page renders the source on each
-- view instead. Deleting an account clears the text.

ALTER TABLE users ADD COLUMN about TEXT NOT NULL DEFAULT '';
