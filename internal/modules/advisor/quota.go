package advisor

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"cloud.google.com/go/firestore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	CooldownDuration  = 20 * time.Second
	DailyRequestLimit = 12
	DailyTokenLimit   = 30000
	EstimatedTokens   = 4700 // 3500 prompt + 1200 response
)

type QuotaManager struct {
	db *firestore.Client
}

type Reservation struct {
	DailyTokensUsed int
}

// ErrCooldown and ErrQuotaExceeded let callers tell a rate-limit refusal apart
// from a genuine failure, so the user is told to wait rather than shown a
// generic error.
var (
	ErrCooldown      = errors.New("analysis cooldown active")
	ErrQuotaExceeded = errors.New("daily analysis quota exceeded")
)

// limitError is a refusal whose text is shown to the user as is.
type limitError struct {
	kind    error
	message string
}

func (e limitError) Error() string { return e.message }
func (e limitError) Unwrap() error { return e.kind }

func NewQuotaManager(db *firestore.Client) *QuotaManager {
	return &QuotaManager{db: db}
}

func (qm *QuotaManager) Reserve(ctx context.Context, userID string) (*Reservation, error) {
	ref := qm.db.Collection("web_ai_limits").Doc(userID)
	var res Reservation
	now := time.Now()

	err := qm.db.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(ref)
		if err != nil && status.Code(err) != codes.NotFound {
			return err
		}

		var data struct {
			DayStart        time.Time `firestore:"dayStart"`
			DailyTokensUsed int       `firestore:"dailyTokensUsed"`
			DailyRequests   int       `firestore:"dailyRequests"`
			LastRequest     time.Time `firestore:"lastRequest"`
		}

		if snap != nil && snap.Exists() {
			snap.DataTo(&data)
		} else {
			data.DayStart = now
		}

		// Rolling 24h reset
		if now.Sub(data.DayStart) >= 24*time.Hour {
			data.DayStart = now
			data.DailyTokensUsed = 0
			data.DailyRequests = 0
		}

		if !data.LastRequest.IsZero() && now.Sub(data.LastRequest) < CooldownDuration {
			wait := int(math.Ceil((CooldownDuration - now.Sub(data.LastRequest)).Seconds()))
			return limitError{ErrCooldown, fmt.Sprintf("Mohon tunggu %d detik sebelum analisis berikutnya.", wait)}
		}

		if data.DailyRequests >= DailyRequestLimit {
			return limitError{ErrQuotaExceeded, fmt.Sprintf("Batas analisis harian tercapai (%d analisis per hari). Coba lagi besok ya.", DailyRequestLimit)}
		}

		if data.DailyTokensUsed+EstimatedTokens > DailyTokenLimit {
			return limitError{ErrQuotaExceeded, "Kuota analisis hari ini sudah habis. Coba lagi besok ya."}
		}

		res.DailyTokensUsed = data.DailyTokensUsed

		docData := map[string]interface{}{
			"dayStart":        data.DayStart,
			"dailyTokensUsed": data.DailyTokensUsed,
			"dailyRequests":   data.DailyRequests + 1,
			"lastRequest":     now,
			"updatedAt":       now,
		}

		if snap == nil || !snap.Exists() {
			return tx.Set(ref, docData)
		}

		return tx.Update(ref, []firestore.Update{
			{Path: "dayStart", Value: data.DayStart},
			{Path: "dailyTokensUsed", Value: data.DailyTokensUsed},
			{Path: "dailyRequests", Value: data.DailyRequests + 1},
			{Path: "lastRequest", Value: now},
			{Path: "updatedAt", Value: now},
		})
	})

	if err != nil {
		return nil, err
	}
	return &res, nil
}

// Commit adds the tokens a finished analysis used. It increments, so two analyses
// running at once (web and bot) both count.
func (qm *QuotaManager) Commit(ctx context.Context, userID string, tokens int) error {
	_, err := qm.db.Collection("web_ai_limits").Doc(userID).Update(ctx, []firestore.Update{
		{Path: "dailyTokensUsed", Value: firestore.Increment(tokens)},
		{Path: "updatedAt", Value: time.Now()},
	})
	return err
}

// Refund gives back a request that produced no answer, including its cooldown.
func (qm *QuotaManager) Refund(ctx context.Context, userID string) error {
	_, err := qm.db.Collection("web_ai_limits").Doc(userID).Update(ctx, []firestore.Update{
		{Path: "dailyRequests", Value: firestore.Increment(-1)},
		{Path: "lastRequest", Value: firestore.Delete},
		{Path: "updatedAt", Value: time.Now()},
	})
	return err
}
