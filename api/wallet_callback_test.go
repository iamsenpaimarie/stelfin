package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/network"

	"github.com/stelfin/stelfin/ledger/store"
)

// walletServer is a Server over a proposal fixture's service, with approve
// tokens configured, so the SEP-7 routes can be driven over HTTP.
func walletServer(t *testing.T, f *proposalFixture) (*Server, *ApproveTokens) {
	t.Helper()
	approvals := newApproveTokens(t)
	transports, _ := testTransports(t)
	srv, err := NewServer(f.svc, newTokens(t), newEnrollTokens(t), newLinkTokens(t), ServerConfig{
		BaseURL:           "https://stelfin.example",
		Transports:        transports,
		Handler:           &stubHandler{},
		TreasuryAddress:   f.treasury.Address(),
		SignFeeBump:       signWith(f.treasury),
		SignProvision:     signProvisionWith(f.treasury),
		NetworkPassphrase: network.TestNetworkPassphrase,
		Approvals:         approvals,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, approvals
}

// mintOverHTTP asks for a callback the way the approve page does, and returns
// the capability out of the callback URL it is handed.
func mintOverHTTP(t *testing.T, srv *Server, approveToken string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/proposal/wallet-link", nil)
	req.Header.Set("Authorization", "Bearer "+approveToken)
	rec := do(t, srv, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("wallet-link: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		CallbackURL string `json:"callback_url"`
		ExpiresAt   string `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.HasPrefix(body.CallbackURL, "https://stelfin.example/v1/proposal/wallet-callback?c=") {
		t.Fatalf("callback_url = %q", body.CallbackURL)
	}
	// The approve token must never travel in the callback URL: that URL is
	// the one that gets logged.
	if strings.Contains(body.CallbackURL, approveToken) {
		t.Fatal("callback URL carries the approve token")
	}
	u, err := url.Parse(body.CallbackURL)
	if err != nil {
		t.Fatalf("parse callback url: %v", err)
	}
	return u.Query().Get("c")
}

// callback posts a signed envelope the way a SEP-7 wallet does: form-encoded,
// in a field named xdr, to the callback URL.
func callback(t *testing.T, srv *Server, capability, signedXDR string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"xdr": {signedXDR}}
	req := httptest.NewRequest(http.MethodPost,
		"/v1/proposal/wallet-callback?c="+url.QueryEscape(capability),
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return do(t, srv, req)
}

func TestWalletCallbackCountsTheSignature(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	view := f.propose(t)
	srv, approvals := walletServer(t, f)

	token, err := approvals.Issue(f.scope, view.Proposal.ID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	capability := mintOverHTTP(t, srv, token)

	rec := callback(t, srv, capability, signEnvelope(t, view.Proposal.XDR, f.treasury))
	if rec.Code != http.StatusOK {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body.String())
	}

	after, err := f.svc.LoadProposal(context.Background(), f.scope, view.Proposal.ID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(after.Signed) != 1 || after.Signed[0] != f.treasury.Address() {
		t.Fatalf("signed = %v, want the treasury key counted", after.Signed)
	}
}

func TestWalletCallbackIsSingleUse(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	view := f.propose(t)
	srv, approvals := walletServer(t, f)

	token, err := approvals.Issue(f.scope, view.Proposal.ID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	capability := mintOverHTTP(t, srv, token)

	if rec := callback(t, srv, capability, signEnvelope(t, view.Proposal.XDR, f.treasury)); rec.Code != http.StatusOK {
		t.Fatalf("first callback: %d %s", rec.Code, rec.Body.String())
	}
	// A replay, even of a perfectly good envelope from the other signer, is
	// refused: the URL is the thing that may have been logged.
	rec := callback(t, srv, capability, signEnvelope(t, view.Proposal.XDR, f.co))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed callback: %d %s, want 401", rec.Code, rec.Body.String())
	}

	after, err := f.svc.LoadProposal(context.Background(), f.scope, view.Proposal.ID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(after.Signed) != 1 {
		t.Fatalf("signed = %v, want only the first signature", after.Signed)
	}
}

func TestWalletCallbackRefusesAnotherProposalsEnvelope(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	view := f.propose(t)
	srv, approvals := walletServer(t, f)

	token, err := approvals.Issue(f.scope, view.Proposal.ID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	capability := mintOverHTTP(t, srv, token)

	// A proposal in another org, signed by its own signer: a valid envelope,
	// just not the one this capability was minted for.
	other := newProposalFixture(t, t.Name()+"-other")
	otherView := other.propose(t)

	rec := callback(t, srv, capability, signEnvelope(t, otherView.Proposal.XDR, other.treasury))
	if rec.Code == http.StatusOK {
		t.Fatalf("callback accepted an envelope for another proposal: %s", rec.Body.String())
	}

	after, err := f.svc.LoadProposal(context.Background(), f.scope, view.Proposal.ID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(after.Signed) != 0 {
		t.Fatalf("signed = %v, want nothing counted", after.Signed)
	}

	// And the capability is spent: failing closed, not open to a retry.
	if rec := callback(t, srv, capability, signEnvelope(t, view.Proposal.XDR, f.treasury)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("retry after a wrong envelope: %d, want 401", rec.Code)
	}
}

func TestWalletCallbackExpires(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	view := f.propose(t)
	srv, _ := walletServer(t, f)
	ctx := context.Background()

	minted, err := f.svc.MintWalletCallback(ctx, f.scope, view.Proposal.ID, time.Now())
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	// Age it past its window in the database, where the expiry is enforced.
	if _, err := f.svc.pool.Exec(ctx, `
		UPDATE wallet_callbacks
		   SET created_at = now() - interval '20 minutes',
		       expires_at = now() - interval '10 minutes'
		 WHERE hash = $1`, walletCallbackHash(minted.Capability)); err != nil {
		t.Fatalf("age callback: %v", err)
	}

	rec := callback(t, srv, minted.Capability, signEnvelope(t, view.Proposal.XDR, f.treasury))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired callback: %d %s, want 401", rec.Code, rec.Body.String())
	}
}

func TestWalletCallbackNeedsACapability(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	view := f.propose(t)
	srv, _ := walletServer(t, f)

	for name, capability := range map[string]string{
		"missing": "",
		"made up": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	} {
		t.Run(name, func(t *testing.T) {
			rec := callback(t, srv, capability, signEnvelope(t, view.Proposal.XDR, f.treasury))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("got %d, want 401", rec.Code)
			}
		})
	}
}

func TestWalletLinkNeedsAnApproveToken(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	srv, _ := walletServer(t, f)

	rec := do(t, srv, httptest.NewRequest(http.MethodPost, "/v1/proposal/wallet-link", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
}

func TestMintingAgainSupersedesTheLiveCallback(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	view := f.propose(t)
	srv, _ := walletServer(t, f)
	ctx := context.Background()

	first, err := f.svc.MintWalletCallback(ctx, f.scope, view.Proposal.ID, time.Now())
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if _, err := f.svc.MintWalletCallback(ctx, f.scope, view.Proposal.ID, time.Now()); err != nil {
		t.Fatalf("mint again: %v", err)
	}

	rec := callback(t, srv, first.Capability, signEnvelope(t, view.Proposal.XDR, f.treasury))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("superseded callback: %d, want 401", rec.Code)
	}
}

func TestWalletCallbackNeverOutlivesItsProposal(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	view := f.propose(t)

	// Minted as if just before the proposal's own window closes.
	now := view.Proposal.ExpiresAt.Add(-time.Minute)
	minted, err := f.svc.MintWalletCallback(context.Background(), f.scope, view.Proposal.ID, now)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if minted.ExpiresAt.After(view.Proposal.ExpiresAt) {
		t.Fatalf("callback expires %s, after its proposal at %s",
			minted.ExpiresAt, view.Proposal.ExpiresAt)
	}
}

func TestStoreRefusesAConsumedOrUnknownCallback(t *testing.T) {
	f := newProposalFixture(t, t.Name())
	if _, err := f.store.ConsumeWalletCallback(context.Background(), walletCallbackHash("nope")); !errors.Is(
		err, store.ErrNoWalletCallback) {
		t.Fatalf("err = %v, want ErrNoWalletCallback", err)
	}
}
