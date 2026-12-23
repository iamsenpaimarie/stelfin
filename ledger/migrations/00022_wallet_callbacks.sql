-- +goose Up

-- A SEP-7 wallet callback: a one-time capability for a phone wallet to hand
-- back one signed proposal envelope.
--
-- Separate from the approve token on purpose. A SEP-7 callback is a URL a
-- wallet POSTs to, so the capability has to live in that URL, and URLs end up
-- in wallet, proxy and access logs. The approve token stays in a fragment and
-- never reaches a log; this capability is allowed to, and is made worth
-- nothing once it has been: single use, minutes long, one proposal, and able
-- only to offer a signature that must still verify against the treasury's own
-- signers. It cannot read a proposal or execute one.
--
-- Only the SHA-256 of the capability is stored, so a database read does not
-- hand out working callbacks.
CREATE TABLE wallet_callbacks (
    hash        text        PRIMARY KEY CHECK (hash ~ '^[0-9a-f]{64}$'),
    org_id      bigint      NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    proposal_id bigint      NOT NULL REFERENCES proposals (id) ON DELETE CASCADE,

    -- Who asked for it. An audit note, like the approve token's owner: who
    -- signed is decided by which key the signature verifies against.
    owner_ref   text        NOT NULL CHECK (owner_ref <> ''),

    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    consumed_at timestamptz,

    CONSTRAINT wallet_callbacks_expires_after_creation CHECK (expires_at > created_at)
);

-- One live callback per person per proposal. Asking again supersedes the old
-- one rather than leaving several usable URLs lying around.
CREATE UNIQUE INDEX wallet_callbacks_live_key
    ON wallet_callbacks (org_id, proposal_id, owner_ref) WHERE consumed_at IS NULL;

CREATE INDEX wallet_callbacks_expiry_idx
    ON wallet_callbacks (expires_at) WHERE consumed_at IS NULL;

-- +goose Down
DROP TABLE wallet_callbacks;
