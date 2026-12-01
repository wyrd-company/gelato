-- Give each unowned repository to the first admin, as migration 1 does for
-- repositories it carries over, then require an owner again.
UPDATE repos
  SET user_id = (SELECT id FROM users WHERE admin = true ORDER BY id LIMIT 1)
  WHERE user_id IS NULL;

ALTER TABLE repos ALTER COLUMN user_id SET NOT NULL;
