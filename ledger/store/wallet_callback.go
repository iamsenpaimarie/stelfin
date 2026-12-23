package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stelfin/stelfin/ledger"
)

// ErrNoWalletCallback reports a wallet callback that is unknown, expired or
// already used. One error for all three, for the same reason as
// ErrNoChallenge: which it was is not something the presenter needs to learn.
var ErrNoWalletCallback = errors.New("store: no live wallet callback")

// WalletCallback is a one-time capability for a phone wallet to hand back one
// signed proposal envelope over SEP-7.
type WalletCallback struct {
	// Hash is the hex SHA-256 of the capability. The capability itself is never
	// stored.
	Hash      string
	Org       ledger.OrgID
	Proposal  ProposalID
	OwnerRef  string
	ExpiresAt time.Time
}

// SaveWalletCallback records a callback, superseding any live one the same
// person holds for the same proposal.
func (s *Store) SaveWalletCallback(ctx context.Context, c WalletCallback) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		DELETE FROM wallet_callbacks
		 WHERE org_id = $1 AND proposal_id = $2 AND owner_ref = $3 AND consumed_at IS NULL`,
		int64(c.Org), int64(c.Proposal), c.OwnerRef,
	); err != nil {
		return fmt.Errorf("store: supersede wallet callback: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO wallet_callbacks (hash, org_id, proposal_id, owner_ref, expires_at)
		VALUES ($1, $2, $3, $4, $5)`,
		c.Hash, int64(c.Org), int64(c.Proposal), c.OwnerRef, c.ExpiresAt,
	); err != nil {
		return fmt.Errorf("store: save wallet callback: %w", err)
	}
	return tx.Commit(ctx)
}

// ConsumeWalletCallback claims a live callback by hash and returns what it was
// minted for.
//
// A conditional UPDATE rather than read-then-write, so two deliveries of the
// same callback cannot both pass. It is claimed before the envelope is looked
// at: a callback that delivered the wrong envelope is spent too, and the page
// mints another.
func (s *Store) ConsumeWalletCallback(ctx context.Context, hash string) (WalletCallback, error) {
	c := WalletCallback{Hash: hash}
	var org, proposal int64
	err := s.pool.QueryRow(ctx, `
		UPDATE wallet_callbacks
		   SET consumed_at = now()
		 WHERE hash = $1
		   AND consumed_at IS NULL
		   AND expires_at > now()
		RETURNING org_id, proposal_id, owner_ref, expires_at`,
		hash,
	).Scan(&org, &proposal, &c.OwnerRef, &c.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return WalletCallback{}, ErrNoWalletCallback
	}
	if err != nil {
		return WalletCallback{}, fmt.Errorf("store: consume wallet callback: %w", err)
	}
	c.Org = ledger.OrgID(org)
	c.Proposal = ProposalID(proposal)
	return c, nil
}
