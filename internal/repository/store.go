package repository

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/akmalkhaniub/omnicard-fx/internal/domain/cards"
	"github.com/google/uuid"
)

var (
	ErrCardNotFound   = errors.New("card not found")
	ErrWalletNotFound = errors.New("wallet not found")
)

type Wallet struct {
	ID        uuid.UUID
	Currency  string
	Balance   int64 // Minor units (cents)
	UpdatedAt time.Time
}

type AuthorizationRecord struct {
	ID                 uuid.UUID
	CardID             uuid.UUID
	Decision           string
	ISOResponseCode    string
	DeclineReason      string
	OriginalAmount     int64
	OriginalCurrency   string
	SettledAmountCents int64
	SettledCurrency    string
	FXRate             float64
	MerchantName       string
	MCC                string
	LatencyMs          int64
	CreatedAt          time.Time
}

type Store struct {
	mu             sync.RWMutex
	cards          map[uuid.UUID]*cards.Card
	wallets        map[uuid.UUID]*Wallet
	authorizations map[uuid.UUID]*AuthorizationRecord
}

func NewStore() *Store {
	return &Store{
		cards:          make(map[uuid.UUID]*cards.Card),
		wallets:        make(map[uuid.UUID]*Wallet),
		authorizations: make(map[uuid.UUID]*AuthorizationRecord),
	}
}

func cloneCard(c *cards.Card) *cards.Card {
	copyCard := *c
	if c.MCCWhitelist != nil {
		copyCard.MCCWhitelist = append([]string(nil), c.MCCWhitelist...)
	}
	if c.MCCBlacklist != nil {
		copyCard.MCCBlacklist = append([]string(nil), c.MCCBlacklist...)
	}
	return &copyCard
}

func (s *Store) SaveCard(card *cards.Card) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cards[card.ID] = cloneCard(card)
}

func (s *Store) GetCard(id uuid.UUID) (*cards.Card, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	c, exists := s.cards[id]
	if !exists {
		return nil, ErrCardNotFound
	}
	return cloneCard(c), nil
}

func (s *Store) UpdateCard(card *cards.Card) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cards[card.ID] = cloneCard(card)
}

func (s *Store) SaveWallet(w *Wallet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	copyWallet := *w
	s.wallets[w.ID] = &copyWallet
}

func (s *Store) GetWallet(id uuid.UUID) (*Wallet, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	w, exists := s.wallets[id]
	if !exists {
		return nil, ErrWalletNotFound
	}
	copyWallet := *w
	return &copyWallet, nil
}

func (s *Store) DeductWalletBalance(walletID uuid.UUID, amountCents int64) error {
	if amountCents <= 0 {
		return fmt.Errorf("deduction amount must be positive: got %d", amountCents)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	w, exists := s.wallets[walletID]
	if !exists {
		return ErrWalletNotFound
	}

	if w.Balance < amountCents {
		return fmt.Errorf("insufficient wallet balance: available %d, required %d", w.Balance, amountCents)
	}

	w.Balance -= amountCents
	w.UpdatedAt = time.Now().UTC()
	return nil
}

// ExecuteAuthorizationDebit atomically verifies card status, spending limits, and wallet funds,
// then deducts the settled amount and increments card spend counters under a single write lock.
// Returns an ISO 8583 response code and decline reason if rejected, or ("00", "", nil) on approval.
func (s *Store) ExecuteAuthorizationDebit(cardID uuid.UUID, settledAmount int64) (string, string, error) {
	if settledAmount <= 0 {
		return "57", "Authorization amount must be strictly positive", nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	card, exists := s.cards[cardID]
	if !exists {
		return "57", "Card does not exist", nil
	}
	if card.Status != cards.StatusActive {
		return "57", fmt.Sprintf("Card is %s", card.Status), nil
	}
	if card.SpendingLimits.PerTransactionCents > 0 && settledAmount > card.SpendingLimits.PerTransactionCents {
		return "61", fmt.Sprintf("Amount %d exceeds per-transaction limit %d", settledAmount, card.SpendingLimits.PerTransactionCents), nil
	}
	if card.SpendingLimits.DailyCents > 0 && (card.DailySpend+settledAmount) > card.SpendingLimits.DailyCents {
		return "61", fmt.Sprintf("Amount exceeds daily spend limit %d", card.SpendingLimits.DailyCents), nil
	}
	if card.SpendingLimits.MonthlyCents > 0 && (card.MonthlySpend+settledAmount) > card.SpendingLimits.MonthlyCents {
		return "61", fmt.Sprintf("Amount exceeds monthly spend limit %d", card.SpendingLimits.MonthlyCents), nil
	}

	w, exists := s.wallets[card.WalletID]
	if !exists {
		return "51", "Cardholder funding wallet not found", nil
	}
	if w.Balance < settledAmount {
		return "51", fmt.Sprintf("Insufficient funds: available %d, required %d", w.Balance, settledAmount), nil
	}

	w.Balance -= settledAmount
	w.UpdatedAt = time.Now().UTC()
	card.DailySpend += settledAmount
	card.MonthlySpend += settledAmount
	return "00", "", nil
}

func (s *Store) SaveAuthorization(auth *AuthorizationRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	copyAuth := *auth
	s.authorizations[auth.ID] = &copyAuth
}

func (s *Store) GetAuthorization(id uuid.UUID) (*AuthorizationRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rec, exists := s.authorizations[id]
	if !exists {
		return nil, fmt.Errorf("authorization %s not found", id)
	}
	copyAuth := *rec
	return &copyAuth, nil
}
