package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stelfin/stelfin/ledger/store"
)

// SEP-7 hand-off to a phone wallet.
//
// A phone has no browser extension, so the approve page offers a SEP-7
// web+stellar:tx link (and a QR code of it) that opens a wallet app. The wallet
// signs and POSTs the envelope back to a callback, rather than submitting it:
// a multisig treasury collects every signature on one envelope, so no single
// wallet may send it to the network.
//
// The callback cannot carry the approve token. SEP-7 callbacks are plain URLs,
// and URLs get logged by wallets, proxies and servers alike. It carries its own
// capability instead, minted by someone who already holds an approve token,
// and made worth little once logged: one proposal, one use, minutes long, and
// able only to offer a signature that must still verify against the
// treasury's own signers. It can neither read the proposal nor execute it.

// walletCallbackTTL bounds how long a minted callback is usable. Long enough to
// unlock a phone, open a wallet and sign; short enough that one found in a log
// later is already dead.
const walletCallbackTTL = 10 * time.Minute

// ErrNoWalletCallback is store.ErrNoWalletCallback, re-exported for callers of
// this package.
var ErrNoWalletCallback = store.ErrNoWalletCallback

// WalletCallback is a freshly minted callback capability.
type WalletCallback struct {
	// Capability is the secret the callback URL carries. Shown once; only its
	// hash is stored.
	Capability string
	ExpiresAt  time.Time
}

// MintWalletCallback issues a one-time capability for scope to hand back one
// signed envelope for proposal id from a wallet app.
func (s *Service) MintWalletCallback(
	ctx context.Context, scope Scope, id store.ProposalID, now time.Time,
) (WalletCallback, error) {
	// Through LoadProposal, so the proposal is expired first if its window has
	// passed, and so the same scoping applies as to reading it.
	view, err := s.LoadProposal(ctx, scope, id)
	if err != nil {
		return WalletCallback{}, err
	}
	if view.Proposal.Status != store.ProposalOpen {
		return WalletCallback{}, store.ErrProposalClosed
	}

	expires := now.Add(walletCallbackTTL)
	if view.Proposal.ExpiresAt.Before(expires) {
		expires = view.Proposal.ExpiresAt
	}
	if !expires.After(now) {
		return WalletCallback{}, store.ErrProposalClosed
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return WalletCallback{}, err
	}
	capability := base64.RawURLEncoding.EncodeToString(raw)

	if err := s.store.SaveWalletCallback(ctx, store.WalletCallback{
		Hash:      walletCallbackHash(capability),
		Org:       scope.Org,
		Proposal:  id,
		OwnerRef:  scope.OwnerRef,
		ExpiresAt: expires,
	}); err != nil {
		return WalletCallback{}, err
	}
	return WalletCallback{Capability: capability, ExpiresAt: expires}, nil
}

// ApproveFromWallet spends a callback capability and records the signed
// envelope it delivered, through exactly the path an approval from the page
// takes.
//
// The capability is claimed before the envelope is looked at, so a callback
// that delivers the wrong envelope is spent too. Failing closed costs the
// signer one more tap on the page; failing open would let a logged URL be
// retried.
func (s *Service) ApproveFromWallet(
	ctx context.Context, capability, signedXDR string,
) (*ProposalView, store.WalletCallback, error) {
	if capability == "" {
		return nil, store.WalletCallback{}, ErrNoWalletCallback
	}
	claimed, err := s.store.ConsumeWalletCallback(ctx, walletCallbackHash(capability))
	if err != nil {
		return nil, store.WalletCallback{}, err
	}
	if signedXDR == "" {
		return nil, claimed, errors.New("api: an approval needs a signed envelope")
	}
	scope := Scope{Org: claimed.Org, OwnerRef: claimed.OwnerRef}
	view, err := s.Approve(ctx, scope, claimed.Proposal, signedXDR, 0)
	return view, claimed, err
}

func walletCallbackHash(capability string) string {
	sum := sha256.Sum256([]byte(capability))
	return hex.EncodeToString(sum[:])
}

// handleWalletLink mints a callback for the holder of an approve token.
//
// The page calls this only after its own checks on the envelope have passed,
// and builds the SEP-7 URI itself from the envelope it verified. The server
// hands back the callback URL and nothing it would have to be trusted for.
func (s *Server) handleWalletLink(w http.ResponseWriter, r *http.Request) {
	scope, id, ok := s.authoriseApprove(w, r)
	if !ok {
		return
	}

	minted, err := s.svc.MintWalletCallback(r.Context(), scope, id, time.Now())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("wallet callback minted",
		"org", int64(scope.Org), "proposal", int64(id), "owner", scope.OwnerRef,
		"callback", walletCallbackHash(minted.Capability)[:8])

	s.writeJSON(w, r, http.StatusOK, map[string]any{
		"callback_url": strings.TrimSuffix(s.cfg.BaseURL, "/") +
			"/v1/proposal/wallet-callback?c=" + url.QueryEscape(minted.Capability),
		"expires_at": minted.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// handleWalletCallback receives the envelope a wallet signed.
//
// SEP-7 has the wallet POST the signed envelope as a form field named xdr.
// Neither the capability nor the envelope is logged: only the first few hex
// characters of the capability's hash, enough to follow one through the logs.
func (s *Server) handleWalletCallback(w http.ResponseWriter, r *http.Request) {
	capability := r.URL.Query().Get("c")

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}
	signedXDR := r.PostForm.Get("xdr")

	view, claimed, err := s.svc.ApproveFromWallet(r.Context(), capability, signedXDR)
	ref := ""
	if capability != "" {
		ref = walletCallbackHash(capability)[:8]
	}
	if errors.Is(err, ErrNoWalletCallback) {
		// Unknown, expired and already used look the same from outside.
		s.log.Warn("wallet callback refused", "callback", ref, "reason", "unknown, expired or used")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err != nil {
		s.log.Warn("wallet callback rejected",
			"org", int64(claimed.Org), "proposal", int64(claimed.Proposal),
			"owner", claimed.OwnerRef, "callback", ref, "error", err)
		s.writeError(w, r, err)
		return
	}
	s.log.Info("wallet callback accepted",
		"org", int64(claimed.Org), "proposal", int64(claimed.Proposal),
		"owner", claimed.OwnerRef, "callback", ref,
		"have", view.Have, "need", view.Need)
	s.writeJSON(w, r, http.StatusOK, map[string]any{
		"status": "accepted",
		"have":   view.Have,
		"need":   view.Need,
		"ready":  view.Ready(),
	})
}
