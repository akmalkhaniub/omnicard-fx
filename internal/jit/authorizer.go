package jit

import (
	"fmt"
	"math"
	"time"

	"github.com/akmalkhaniub/omnicard-fx/internal/domain/cards"
	"github.com/akmalkhaniub/omnicard-fx/internal/domain/fx"
	"github.com/akmalkhaniub/omnicard-fx/internal/repository"
	"github.com/google/uuid"
)

type DecisionResult struct {
	ID                 uuid.UUID
	Decision           string // APPROVED / DECLINED
	ISOResponseCode    string // 00, 51, 54, 57, 61
	DeclineReason      string
	SettledAmountCents int64
	SettledCurrency    string
	FXRate             float64
	LatencyMs          int64
	CreatedAt          time.Time
}

type Authorizer struct {
	store    *repository.Store
	fxEngine *fx.Engine
}

func NewAuthorizer(store *repository.Store, fxEngine *fx.Engine) *Authorizer {
	return &Authorizer{
		store:    store,
		fxEngine: fxEngine,
	}
}

func (a *Authorizer) Authorize(cardID uuid.UUID, amountCents int64, currency string, merchant string, mcc string) (*DecisionResult, error) {
	start := time.Now()

	if amountCents <= 0 {
		return a.decline(cardID, "57", "Authorization amount must be strictly positive", amountCents, currency, amountCents, currency, 0, merchant, mcc, start), nil
	}
	if currency == "" {
		return a.decline(cardID, "57", "Transaction currency is required", amountCents, currency, amountCents, currency, 0, merchant, mcc, start), nil
	}

	card, err := a.store.GetCard(cardID)
	if err != nil {
		return a.decline(cardID, "57", "Card does not exist", amountCents, currency, amountCents, currency, 0, merchant, mcc, start), nil
	}

	// 1. Status Check
	if card.Status != cards.StatusActive {
		return a.decline(cardID, "57", fmt.Sprintf("Card is %s", card.Status), amountCents, currency, amountCents, card.Currency, 0, merchant, mcc, start), nil
	}

	// 2. MCC Filter Check
	if len(card.MCCBlacklist) > 0 {
		for _, blockedMCC := range card.MCCBlacklist {
			if blockedMCC == mcc {
				return a.decline(cardID, "57", fmt.Sprintf("Merchant Category Code %s is blocked", mcc), amountCents, currency, amountCents, card.Currency, 0, merchant, mcc, start), nil
			}
		}
	}
	if len(card.MCCWhitelist) > 0 {
		allowed := false
		for _, allowedMCC := range card.MCCWhitelist {
			if allowedMCC == mcc {
				allowed = true
				break
			}
		}
		if !allowed {
			return a.decline(cardID, "57", fmt.Sprintf("Merchant Category Code %s is not permitted", mcc), amountCents, currency, amountCents, card.Currency, 0, merchant, mcc, start), nil
		}
	}

	// 3. Currency Conversion (Dynamic FX) before limit & balance checks so limits evaluate in card currency
	settledAmount := amountCents
	settledCurrency := card.Currency
	fxRate := 1.0

	if currency != card.Currency {
		rate, err := a.fxEngine.GetRate(currency, card.Currency, 50) // 50 bps spread
		if err != nil {
			return a.decline(cardID, "57", fmt.Sprintf("Currency conversion error: %v", err), amountCents, currency, amountCents, card.Currency, 0, merchant, mcc, start), nil
		}
		fxRate = rate
		settledAmount = int64(math.Round(float64(amountCents) * rate))
	}

	// 4. Atomic spending limits, wallet balance check, deduction, and velocity increment
	isoCode, declineReason, err := a.store.ExecuteAuthorizationDebit(cardID, settledAmount)
	if err != nil {
		return nil, err
	}
	if isoCode != "00" {
		return a.decline(cardID, isoCode, declineReason, amountCents, currency, settledAmount, settledCurrency, fxRate, merchant, mcc, start), nil
	}

	latency := time.Since(start).Milliseconds()
	authID := uuid.New()

	rec := &repository.AuthorizationRecord{
		ID:                 authID,
		CardID:             card.ID,
		Decision:           "APPROVED",
		ISOResponseCode:    "00",
		OriginalAmount:     amountCents,
		OriginalCurrency:   currency,
		SettledAmountCents: settledAmount,
		SettledCurrency:    settledCurrency,
		FXRate:             fxRate,
		MerchantName:       merchant,
		MCC:                mcc,
		LatencyMs:          latency,
		CreatedAt:          time.Now().UTC(),
	}
	a.store.SaveAuthorization(rec)

	return &DecisionResult{
		ID:                 authID,
		Decision:           "APPROVED",
		ISOResponseCode:    "00",
		SettledAmountCents: settledAmount,
		SettledCurrency:    settledCurrency,
		FXRate:             fxRate,
		LatencyMs:          latency,
		CreatedAt:          rec.CreatedAt,
	}, nil
}

func (a *Authorizer) decline(
	cardID uuid.UUID,
	isoCode string,
	reason string,
	origAmount int64,
	origCurrency string,
	settledAmount int64,
	settledCurrency string,
	fxRate float64,
	merchant string,
	mcc string,
	start time.Time,
) *DecisionResult {
	latency := time.Since(start).Milliseconds()
	authID := uuid.New()

	rec := &repository.AuthorizationRecord{
		ID:                 authID,
		CardID:             cardID,
		Decision:           "DECLINED",
		ISOResponseCode:    isoCode,
		DeclineReason:      reason,
		OriginalAmount:     origAmount,
		OriginalCurrency:   origCurrency,
		SettledAmountCents: settledAmount,
		SettledCurrency:    settledCurrency,
		FXRate:             fxRate,
		MerchantName:       merchant,
		MCC:                mcc,
		LatencyMs:          latency,
		CreatedAt:          time.Now().UTC(),
	}
	a.store.SaveAuthorization(rec)

	return &DecisionResult{
		ID:                 authID,
		Decision:           "DECLINED",
		ISOResponseCode:    isoCode,
		DeclineReason:      reason,
		SettledAmountCents: settledAmount,
		SettledCurrency:    settledCurrency,
		FXRate:             fxRate,
		LatencyMs:          latency,
		CreatedAt:          rec.CreatedAt,
	}
}
