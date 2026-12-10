package rivian

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Rivian's Charging history, as the owner app reads it. Two operations on
// Rivian's consumer gateway (DefaultEndpoint), where the app sends them:
//
//   - GetCompletedSessionSummaries: one row per completed session with the
//     billed total. It takes no arguments and returns the whole history, so
//     the first call per user is also the backfill.
//   - GetDetailedSessionInfoByTxnId: asked for the charger's name, vendor
//     and isHomeCharger ONLY. The app's document also selects the charger
//     address, the order and the payment-method card (brand, last four);
//     none of that is selected here, so none of it can reach us, be logged
//     or be stored. Do not add fields to these documents without the
//     privacy review (the data list in web/src/content/privacy.md).
//
// Both go through doGraphQLAt like every other call, so the kill switch,
// the breaker, the upstream bucket and the per-operation metrics label
// (the OperationName below) apply.

const qCompletedSessionSummaries = `query GetCompletedSessionSummaries {
  getCompletedSessionSummaries {
    transactionId startInstant endInstant totalCost rangeAddedKm totalEnergyKwh vendor currencyCode city
  }
}`

const qSessionCharger = `query GetDetailedSessionInfoByTxnId($transactionId: ID!) {
  getDetailedSessionInfoByTxnId(transactionId: $transactionId) {
    charger { name vendor isHomeCharger }
  }
}`

// SessionSummary is one row of Rivian's Charging history.
type SessionSummary struct {
	TransactionID string
	StartedAt     time.Time
	EndedAt       time.Time
	// TotalCost is what Rivian billed; nil when the session has no cost
	// (the app shows nothing for it). Currency is its ISO code.
	TotalCost    *float64
	Currency     string
	EnergyKWh    *float64
	RangeAddedKm *float64
	Vendor       string
	City         string
}

// SessionCharger is the little the detail call is allowed to return.
type SessionCharger struct {
	Name   string
	Vendor string
	// IsHome is Rivian's isHomeCharger; nil when not reported.
	IsHome *bool
}

// ReceiptSource is what the receipts sync needs from a Rivian account.
// *LiveClient implements it.
type ReceiptSource interface {
	CompletedSessionSummaries(ctx context.Context) ([]SessionSummary, error)
	SessionCharger(ctx context.Context, transactionID string) (*SessionCharger, error)
}

type completedSessionsData struct {
	GetCompletedSessionSummaries []struct {
		TransactionID string   `json:"transactionId"`
		StartInstant  string   `json:"startInstant"`
		EndInstant    string   `json:"endInstant"`
		TotalCost     *float64 `json:"totalCost"`
		RangeAddedKm  *float64 `json:"rangeAddedKm"`
		TotalEnergy   *float64 `json:"totalEnergyKwh"`
		Vendor        *string  `json:"vendor"`
		CurrencyCode  *string  `json:"currencyCode"`
		City          *string  `json:"city"`
	} `json:"getCompletedSessionSummaries"`
}

// CompletedSessionSummaries returns the user's completed charging sessions
// with what Rivian billed. Rows without a transaction id or a parseable
// window are dropped.
func (c *LiveClient) CompletedSessionSummaries(ctx context.Context) ([]SessionSummary, error) {
	headers, err := c.sessionHeaders()
	if err != nil {
		return nil, err
	}
	data, err := doGraphQLAt[completedSessionsData](ctx, c, c.receiptsEndpoint(), graphQLRequest{
		OperationName: "GetCompletedSessionSummaries",
		Query:         qCompletedSessionSummaries,
		Variables:     struct{}{},
	}, headers)
	if err != nil {
		return nil, fmt.Errorf("GetCompletedSessionSummaries: %w", err)
	}
	out := make([]SessionSummary, 0, len(data.GetCompletedSessionSummaries))
	dropped := 0
	for _, r := range data.GetCompletedSessionSummaries {
		start, e1 := parseInstant(r.StartInstant)
		end, e2 := parseInstant(r.EndInstant)
		if r.TransactionID == "" || e1 != nil || e2 != nil || !end.After(start) {
			dropped++
			continue
		}
		s := SessionSummary{
			TransactionID: r.TransactionID, StartedAt: start, EndedAt: end,
			TotalCost: r.TotalCost, EnergyKWh: r.TotalEnergy, RangeAddedKm: r.RangeAddedKm,
		}
		if r.CurrencyCode != nil {
			s.Currency = strings.ToUpper(strings.TrimSpace(*r.CurrencyCode))
		}
		if r.Vendor != nil {
			s.Vendor = strings.TrimSpace(*r.Vendor)
		}
		if r.City != nil {
			s.City = strings.TrimSpace(*r.City)
		}
		out = append(out, s)
	}
	// A whole list that cannot be read is a format change, not an empty
	// history: say so instead of syncing "0 receipts" forever.
	if len(out) == 0 && dropped > 0 {
		return nil, fmt.Errorf("GetCompletedSessionSummaries: none of %d rows readable (id or time format)", dropped)
	}
	return out, nil
}

type sessionChargerData struct {
	GetDetailedSessionInfoByTxnId *struct {
		Charger *struct {
			Name          *string `json:"name"`
			Vendor        *string `json:"vendor"`
			IsHomeCharger *bool   `json:"isHomeCharger"`
		} `json:"charger"`
	} `json:"getDetailedSessionInfoByTxnId"`
}

// SessionCharger returns the charger name, vendor and isHomeCharger for a
// transaction, or nil when Rivian has no charger for it.
func (c *LiveClient) SessionCharger(ctx context.Context, transactionID string) (*SessionCharger, error) {
	if strings.TrimSpace(transactionID) == "" {
		return nil, errors.New("rivian: transactionID is required")
	}
	headers, err := c.sessionHeaders()
	if err != nil {
		return nil, err
	}
	data, err := doGraphQLAt[sessionChargerData](ctx, c, c.receiptsEndpoint(), graphQLRequest{
		OperationName: "GetDetailedSessionInfoByTxnId",
		Query:         qSessionCharger,
		Variables:     map[string]any{"transactionId": transactionID},
	}, headers)
	if err != nil {
		return nil, fmt.Errorf("GetDetailedSessionInfoByTxnId: %w", err)
	}
	d := data.GetDetailedSessionInfoByTxnId
	if d == nil || d.Charger == nil {
		return nil, nil
	}
	out := &SessionCharger{IsHome: d.Charger.IsHomeCharger}
	if d.Charger.Name != nil {
		out.Name = strings.TrimSpace(*d.Charger.Name)
	}
	if d.Charger.Vendor != nil {
		out.Vendor = strings.TrimSpace(*d.Charger.Vendor)
	}
	return out, nil
}

// receiptsEndpoint is where the receipts calls go: the consumer gateway, where Rivian's own app sends both operations
// (it never calls the chrg/user endpoint). Tests point it elsewhere with chargingEndpoint.
func (c *LiveClient) receiptsEndpoint() string {
	if c.chargingEndpoint != "" {
		return c.chargingEndpoint
	}
	if c.endpoint != "" {
		return c.endpoint
	}
	return DefaultEndpoint
}

// chargingProbeEndpoint is the chrg/user endpoint the admin charging probes (schema, field) still read; nothing else does.
func (c *LiveClient) chargingProbeEndpoint() string {
	if c.chargingEndpoint != "" {
		return c.chargingEndpoint
	}
	return DefaultChargingEndpoint
}

// instantLayouts are the forms Rivian's charging gateway sends an instant in.
// The owner app tells them apart by which of 'T', 'Z' and '.' the string has
// and reads zone-less ones as UTC: ISO 8601 with a zone, microseconds without
// one, whole seconds without one, and a space-separated form.
var instantLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
}

func parseInstant(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("empty instant")
	}
	for _, layout := range instantLayouts {
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, errors.New("unrecognised instant format")
}

// QSessionChargerForTest exposes the detail document to the privacy test in
// internal/receipts.
func QSessionChargerForTest() string { return qSessionCharger }
