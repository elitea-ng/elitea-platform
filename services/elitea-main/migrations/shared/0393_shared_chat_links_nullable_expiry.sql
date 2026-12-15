-- Share links may have no expiry, when the administrator allows it (issue 3749).
--
-- 0103 made `expires_at` NOT NULL on purpose: a link with no end of life is a
-- bearer credential nobody remembers to revoke, and the column made "no
-- expiry" unrepresentable. The platform setting `share_links`
-- (`share_link_max_lifetime`) now lets an administrator choose `never` as the
-- longest lifetime. Only then does the API create a link with a NULL
-- expires_at; the default and every other value still bound it.
--
-- NULL means "no expiry". Every reader treats it so: the anonymous lookup
-- (`expires_at IS NULL OR expires_at > now()`) and the owner listing (active
-- while not revoked). The expiry index stays as it is; a btree indexes NULLs,
-- so a link that never expires has an entry there that no sweep selects (the
-- sweeps compare against a date). Existing rows keep their dates; lowering the setting later does not rewrite them.
--
-- 0103 is not edited: an applied migration is never changed.

ALTER TABLE elitea_chat.shared_chat_links
    ALTER COLUMN expires_at DROP NOT NULL;

COMMENT ON COLUMN elitea_chat.shared_chat_links.expires_at IS
    'When the link stops working; NULL for a link that never expires, which the platform setting share_links.share_link_max_lifetime = never allows.';
