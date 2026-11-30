package jit

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akmalkhaniub/omnicard-fx/internal/domain/cards"
	"github.com/akmalkhaniub/omnicard-fx/internal/domain/fx"
	"github.com/akmalkhaniub/omnicard-fx/internal/repository"
	"github.com/google/uuid"
)

func newTestFixture(balance int64, perTx int64, daily int64, monthly int64) (*Authorizer, *repository.Store, *cards.Card, *repository.Wallet) {
	store := repository.NewStore()
	fxEngine := fx.NewEngine()
	auth := NewAuthorizer(store, fxEngine)

	wallet := &repository.Wallet{
		ID:        uuid.New(),
		Currency:  "USD",
		Balance:   balance,
		UpdatedAt: time.Now().UTC(),
	}
	store.SaveWallet(wallet)

	card := &cards.Card{
		ID:             uuid.New(),
		WalletID:       wallet.ID,
		CardholderName: "Test User",
		Currency:       "USD",
		Status:         cards.StatusActive,
		SpendingLimits: cards.SpendingLimits{
			PerTransactionCents: perTx,
			DailyCents:          daily,
			MonthlyCents:        monthly,
		},
		CreatedAt: time.Now().UTC(),
	}
	store.SaveCard(card)
	return auth, store, card, wallet
}

func TestAuthorize_RejectsNonPositiveAmount(t *testing.T) {
	auth, store, card, wallet := newTestFixture(50000, 10000, 20000, 100000)

	for _, amt := range []int64{0, -5000} {
		res, err := auth.Authorize(card.ID, amt, "USD", "Refund Exploit", "5411")
		if err != nil {
			t.Fatalf("unexpected error for amount %d: %v", amt, err)
		}
		if res.Decision != "DECLINED" || res.ISOResponseCode != "57" {
			t.Fatalf("expected DECLINED (57) for amount %d, got %s (%s)", amt, res.Decision, res.ISOResponseCode)
		}
	}

	w, _ := store.GetWallet(wallet.ID)
	if w.Balance != 50000 {
		t.Fatalf("wallet balance must remain unchanged at 50000, got %d", w.Balance)
	}
}

func TestAuthorize_EnforcesCrossCurrencyLimitsInCardCurrency(t *testing.T) {
	// Per-transaction limit is $100.00 USD (10,000 cents).
	// 95.00 EUR * ~1.0924 = ~10,378 USD cents > 10,000 limit -> MUST DECLINE (61).
	auth, store, card, wallet := newTestFixture(100000, 10000, 50000, 200000)

	res, err := auth.Authorize(card.ID, 9500, "EUR", "Paris Boutique", "5651")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Decision != "DECLINED" || res.ISOResponseCode != "61" {
		t.Fatalf("expected DECLINED (61) for converted EUR amount exceeding USD per-tx limit, got %s (%s)", res.Decision, res.ISOResponseCode)
	}

	w, _ := store.GetWallet(wallet.ID)
	if w.Balance != 100000 {
		t.Fatalf("expected wallet balance untouched at 100000, got %d", w.Balance)
	}
}

func TestAuthorize_EnforcesMonthlyLimit(t *testing.T) {
	auth, _, card, _ := newTestFixture(100000, 50000, 50000, 15000)

	r1, _ := auth.Authorize(card.ID, 10000, "USD", "Merchant A", "5411")
	if r1.Decision != "APPROVED" {
		t.Fatalf("expected first purchase approved, got %s", r1.Decision)
	}

	r2, _ := auth.Authorize(card.ID, 6000, "USD", "Merchant B", "5411")
	if r2.Decision != "DECLINED" || r2.ISOResponseCode != "61" {
		t.Fatalf("expected DECLINED (61) for monthly limit breach, got %s (%s)", r2.Decision, r2.ISOResponseCode)
	}
}

func TestAuthorize_MCCWhitelist(t *testing.T) {
	auth, store, card, _ := newTestFixture(50000, 20000, 50000, 100000)
	card.MCCWhitelist = []string{"5812"}
	store.UpdateCard(card)

	declined, _ := auth.Authorize(card.ID, 1000, "USD", "Hardware Store", "5251")
	if declined.Decision != "DECLINED" || declined.ISOResponseCode != "57" {
		t.Fatalf("expected DECLINED (57) for non-whitelisted MCC, got %s (%s)", declined.Decision, declined.ISOResponseCode)
	}

	approved, _ := auth.Authorize(card.ID, 1000, "USD", "Cafe", "5812")
	if approved.Decision != "APPROVED" {
		t.Fatalf("expected APPROVED for whitelisted MCC, got %s", approved.Decision)
	}
}

func TestAuthorize_ConcurrentDailyLimitAtomic(t *testing.T) {
	// Wallet has $1,000, daily limit is $100 (10,000 cents).
	// 20 concurrent $40 (4,000 cent) authorizations -> at most 2 can succeed ($80 <= $100).
	auth, store, card, wallet := newTestFixture(100000, 10000, 10000, 100000)

	const workers = 20
	var wg sync.WaitGroup
	var approvedCount int64
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := auth.Authorize(card.ID, 4000, "USD", "Concurrent Merchant", "5411")
			if err == nil && res.Decision == "APPROVED" {
				atomic.AddInt64(&approvedCount, 1)
			}
		}()
	}

	close(start)
	wg.Wait()

	if approvedCount != 2 {
		t.Fatalf("expected exactly 2 approvals under $100 daily limit, got %d", approvedCount)
	}

	updatedCard, _ := store.GetCard(card.ID)
	if updatedCard.DailySpend != 8000 {
		t.Fatalf("expected exact DailySpend 8000, got %d", updatedCard.DailySpend)
	}

	updatedWallet, _ := store.GetWallet(wallet.ID)
	if updatedWallet.Balance != 92000 {
		t.Fatalf("expected exact wallet balance 92000, got %d", updatedWallet.Balance)
	}
}
