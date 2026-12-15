-- +goose Up
-- Store now stores SHA-256 hex of invitation tokens (plaintext returned once
-- to the creator). Hash pending invitations created before this change so
-- their links keep working. Rows already hashed are 64 lowercase hex chars;
-- a plaintext token of exactly that shape would be double-hashed, which is
-- why the length/charset guard matches the store's token format check.
UPDATE team_invitations
SET token = encode(sha256(token::bytea), 'hex')
WHERE token !~ '^[0-9a-f]{64}$';

-- +goose Down
-- Irreversible: plaintext invitation tokens cannot be recovered from hashes.
-- Pending invitations issued before the upgrade must be re-sent.
SELECT 1;
