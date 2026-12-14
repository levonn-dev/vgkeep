-- Keys registered before this column are Ed25519, used under the JWS alg EdDSA.
ALTER TABLE signing_keys ADD COLUMN alg text NOT NULL DEFAULT 'EdDSA';
ALTER TABLE signing_keys ALTER COLUMN alg DROP DEFAULT;
