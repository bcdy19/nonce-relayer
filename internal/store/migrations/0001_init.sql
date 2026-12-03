-- The chain this database belongs to. The relayer refuses to start against a different chain.
CREATE TABLE network (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    chain_id   bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Signing wallets. One relayer instance at a time holds a signer's lease. lease_epoch is the fencing
-- token: it goes up on every takeover, and every write made for the signer checks it, so an instance
-- that lost its lease (paused, partitioned) cannot hand out nonces or record transactions any more.
-- Running relayer instances. Each one shares the signers out evenly with the instances seen recently.
CREATE TABLE instances (
    id      text PRIMARY KEY,
    seen_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE signers (
    address     bytea PRIMARY KEY CHECK (octet_length(address) = 20),
    label       text NOT NULL UNIQUE,
    next_nonce  bigint NOT NULL DEFAULT 0 CHECK (next_nonce >= 0),
    enabled     boolean NOT NULL DEFAULT true,
    lease_owner text,
    lease_epoch bigint NOT NULL DEFAULT 0,
    lease_until timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- What callers asked to send. A request gets a signer and a nonce only when a signer worker picks it up.
CREATE TABLE requests (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    idempotency_key text NOT NULL UNIQUE,
    to_address      bytea NOT NULL CHECK (octet_length(to_address) = 20),
    value_wei       numeric(78, 0) NOT NULL DEFAULT 0 CHECK (value_wei >= 0),
    data            bytea NOT NULL DEFAULT '\x',
    gas_limit       bigint NOT NULL CHECK (gas_limit > 0),
    status          text NOT NULL DEFAULT 'queued'
                    CHECK (status IN ('queued', 'pending', 'confirmed', 'reverted', 'failed', 'cancelled')),
    signer          bytea REFERENCES signers (address),
    nonce           bigint,
    error           text,
    -- The caller asked to cancel while the request held a nonce: its slot gets a 0-ETH fill instead.
    cancel_requested boolean NOT NULL DEFAULT false,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CHECK ((signer IS NULL) = (nonce IS NULL))
);

CREATE INDEX requests_queued ON requests (id) WHERE status = 'queued';

-- One row per (signer, nonce) the relayer handed out. A nonce is used exactly once on chain and the
-- next one cannot be mined before it, so every slot has to end up mined: a slot whose request went
-- away is filled with a 0-ETH transfer to the signer itself. request_id is NULL for such a gap fill.
-- assigned: nonce handed out, nothing signed yet. broadcast: at least one signed attempt exists.
-- mined: one attempt is in a block (mined_status is its receipt status). confirmed: deep enough.
-- external: the chain used the nonce for a transaction the relayer never signed.
CREATE TABLE nonce_slots (
    signer           bytea NOT NULL REFERENCES signers (address),
    nonce            bigint NOT NULL CHECK (nonce >= 0),
    request_id       bigint UNIQUE REFERENCES requests (id),
    state            text NOT NULL
                     CHECK (state IN ('assigned', 'broadcast', 'mined', 'confirmed', 'external')),
    epoch            bigint NOT NULL,
    mined_hash       bytea,
    mined_block      bigint,
    mined_block_hash bytea,
    mined_status     smallint,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (signer, nonce),
    CHECK ((state IN ('mined', 'confirmed')) = (mined_hash IS NOT NULL))
);

CREATE INDEX nonce_slots_open ON nonce_slots (signer, nonce) WHERE state IN ('assigned', 'broadcast', 'mined');

-- Every transaction signed for a slot. A replacement for a stuck transaction is a new attempt with the
-- same nonce and higher fees; any of them may be the one that gets mined, so all are watched. The raw
-- transaction is stored before it is broadcast, so a lost RPC response never leaves an unknown hash.
CREATE TABLE attempts (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    signer       bytea NOT NULL,
    nonce        bigint NOT NULL,
    tx_hash      bytea NOT NULL UNIQUE CHECK (octet_length(tx_hash) = 32),
    raw_tx       bytea NOT NULL,
    kind         text NOT NULL CHECK (kind IN ('original', 'replacement', 'fill')),
    max_fee_wei  numeric(78, 0) NOT NULL,
    tip_wei      numeric(78, 0) NOT NULL,
    gas_limit    bigint NOT NULL,
    epoch        bigint NOT NULL,
    broadcasts   integer NOT NULL DEFAULT 0,
    last_sent_at timestamptz,
    last_result  text,
    last_error   text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (signer, nonce) REFERENCES nonce_slots (signer, nonce)
);

CREATE INDEX attempts_slot ON attempts (signer, nonce);

-- What happened to each slot, in order. The console draws the nonce timeline from this.
CREATE TABLE slot_events (
    id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    signer   bytea NOT NULL,
    nonce    bigint NOT NULL,
    event    text NOT NULL,
    detail   jsonb NOT NULL DEFAULT '{}',
    instance text NOT NULL,
    at       timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX slot_events_slot ON slot_events (signer, nonce, id);
