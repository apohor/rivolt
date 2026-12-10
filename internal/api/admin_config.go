package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/apohor/rivolt/internal/adminconfig"
	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/flags"
)

// The admin Configuration API (internal/adminconfig is the registry):
//
//	GET /api/admin/config                 every registered setting with its stored value and version
//	PUT /api/admin/config/flags/{name}    change an editable one
//
// A change carries the version the admin read (if_updated_at) and is refused
// with 409 if the row changed since; a high-risk setting also needs its name
// typed (confirm). Every user or vehicle id the value names must exist. The
// route is audited (admin_audit) with a before/after summary.

// configFlagStore is the part of *flags.Store these handlers use.
type configFlagStore interface {
	Rows(ctx context.Context, names []string) (map[string]flags.Row, error)
	SetIfUnchanged(ctx context.Context, name string, value json.RawMessage, actor string, ifUpdatedAt time.Time, auditID int64) (time.Time, error)
	History(ctx context.Context, auditID int64) (flags.HistoryRow, error)
}

// refChecker reports the ids in refs that name no user or vehicle.
type refChecker func(ctx context.Context, refs adminconfig.Refs) (unknown []string, err error)

type configItem struct {
	adminconfig.Entry
	Value     json.RawMessage `json:"value"`
	UpdatedAt *time.Time      `json:"updated_at"` // null: no row stored (the flag reads as its default)
	UpdatedBy string          `json:"updated_by,omitempty"`
	// Effective is the value as the running code reads it (unknown keys
	// ignored, durations clamped); the UI shows on or off from this, never
	// from the strict check.
	Effective any `json:"effective,omitempty"`
	// Malformed: the stored value doesn't decode at all, so the running code
	// reads the flag as off (Effective is the off state).
	Malformed bool `json:"malformed,omitempty"`
	// Warnings: what the strict check (the one a change must pass) finds
	// wrong with a stored value the code still reads, e.g. an unknown key or
	// a clamped duration. Saving it again through this route cleans it.
	Warnings []string `json:"warnings,omitempty"`
}

func newConfigItem(e adminconfig.Entry, row flags.Row) configItem {
	it := configItem{Entry: e, Value: row.Value, UpdatedBy: row.UpdatedBy}
	if !row.Missing {
		at := row.UpdatedAt
		it.UpdatedAt = &at
	}
	if e.Editable {
		it.Effective, it.Malformed = e.Effective(row.Value)
		it.Warnings = e.Warnings(row.Value)
	}
	return it
}

func handleAdminConfigGet(store configFlagStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "flags store unavailable"})
			return
		}
		rows, err := store.Rows(r.Context(), adminconfig.Names())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not read the flags"})
			return
		}
		items := make([]configItem, 0, len(adminconfig.Entries))
		for _, e := range adminconfig.Entries {
			items = append(items, newConfigItem(e, rows[e.Name]))
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "refresh_seconds": int(flags.DefaultPollInterval / time.Second)})
	}
}

type configPutRequest struct {
	Value       json.RawMessage `json:"value"`
	IfUpdatedAt string          `json:"if_updated_at"` // the row's updated_at as read; "" when there was no row
	Confirm     string          `json:"confirm"`
	// RevertOf: the audit row whose change this puts back (recorded in the audit details only).
	RevertOf int64 `json:"revert_of,omitempty"`
}

func handleAdminConfigFlagPut(store configFlagStore, refs refChecker, e adminconfig.Entry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "flags store unavailable"})
			return
		}
		var req configPutRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad request: " + err.Error()})
			return
		}
		if v := bytes.TrimSpace(req.Value); len(v) == 0 || bytes.Equal(v, []byte("null")) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "value is required (an object; {} turns the setting off)"})
			return
		}
		var ifAt time.Time
		if s := strings.TrimSpace(req.IfUpdatedAt); s != "" {
			t, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "if_updated_at must be the updated_at you read"})
				return
			}
			ifAt = t
		}
		if e.Risk == adminconfig.RiskHigh && strings.TrimSpace(req.Confirm) != e.Name {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("type %s to confirm this change", e.Name), "confirm_required": true})
			return
		}
		// A revert must name a recorded change to this same setting.
		if req.RevertOf != 0 {
			h, err := store.History(r.Context(), req.RevertOf)
			if err != nil && !errors.Is(err, flags.ErrNoHistory) {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not read the change being reverted"})
				return
			}
			if err != nil || h.Name != e.Name {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "revert_of must name a recorded change to this setting"})
				return
			}
		}
		value, err := e.Validate(req.Value)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if refs != nil {
			unknown, err := refs(r.Context(), e.References(value))
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not check the ids"})
				return
			}
			if len(unknown) > 0 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unknown ids: " + strings.Join(unknown, ", "), "unknown": unknown})
				return
			}
		}
		actor := "admin"
		if uid, ok := auth.UserFromContext(r.Context()); ok {
			actor = uid.String()
		}
		if _, err := store.SetIfUnchanged(r.Context(), e.Name, value, actor, ifAt, auditIDFrom(r.Context())); err != nil {
			if errors.Is(err, flags.ErrStale) {
				cur, _ := store.Rows(r.Context(), []string{e.Name})
				writeJSON(w, http.StatusConflict, map[string]any{"error": "someone changed this setting after you loaded it; review the current value", "current": newConfigItem(e, cur[e.Name])})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "could not save the setting"})
			return
		}
		rows, err := store.Rows(r.Context(), []string{e.Name})
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"saved": true})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"saved": true, "item": newConfigItem(e, rows[e.Name])})
	}
}

// handleAdminConfigHistory — GET /api/admin/config/history/{audit_id}: the
// change an audit row made to a registry setting, with the value before as
// the code reads it (what Revert proposes) and the setting as it is now.
func handleAdminConfigHistory(store configFlagStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store") // full flag values, user ids included
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "flags store unavailable"})
			return
		}
		id, err := strconv.ParseInt(chi.URLParam(r, "audit_id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid audit id"})
			return
		}
		h, err := store.History(r.Context(), id)
		if errors.Is(err, flags.ErrNoHistory) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "that change can't be reverted here (no stored value)"})
			return
		}
		if err != nil {
			serverError(w, r, "admin config history", err)
			return
		}
		e, ok := adminconfig.Find(h.Name)
		if !ok || !e.Editable {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "that setting is not edited on the settings page"})
			return
		}
		rows, err := store.Rows(r.Context(), []string{e.Name})
		if err != nil {
			serverError(w, r, "admin config history", err)
			return
		}
		// A change made when no row was stored goes back to the flag's default: its value read from nothing.
		raw := h.Before
		if raw == nil {
			raw = json.RawMessage("{}")
		}
		before, malformed := e.Effective(raw)
		item := newConfigItem(e, rows[e.Name])
		// changed_since: the setting reads differently now than right after that change, so reverting it
		// also undoes what was changed later.
		after, _ := e.Effective(h.After)
		writeJSON(w, http.StatusOK, map[string]any{
			"audit_id": h.AuditID, "name": h.Name, "at": h.At, "actor": h.Actor,
			"before": h.Before, "before_missing": h.Before == nil, "before_effective": before, "before_malformed": malformed,
			"after": h.After, "after_effective": after, "changed_since": !sameJSON(after, item.Effective),
			"item": item,
		})
	}
}

// sameJSON compares two decoded values by their JSON (maps marshal with sorted keys).
func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// configAuditSpec audits one registry entry's route: the summary of the
// value stored before and of the value asked for (switches and counts only).
func configAuditSpec(store configFlagStore, e adminconfig.Entry) auditSpec {
	return auditSpec{
		action: "flag." + e.AuditName(), targetType: "flag", targetID: e.AuditName(),
		custom: func(body map[string]any) map[string]any {
			raw, err := json.Marshal(body["value"])
			if err != nil || body["value"] == nil {
				return nil
			}
			out := e.Summary(raw)
			if n, ok := body["revert_of"].(float64); ok && n > 0 && out != nil {
				out["revert_of"] = int64(n)
			}
			return out
		},
		beforeCtx: func(ctx context.Context) map[string]any {
			if store == nil {
				return nil
			}
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			rows, err := store.Rows(ctx, []string{e.Name})
			if err != nil {
				return map[string]any{"unread": true}
			}
			return e.Summary(rows[e.Name].Value)
		},
	}
}

// dbRefChecker checks user ids against users and vehicle ids against
// vehicles.rivian_vehicle_id.
func dbRefChecker(d *sql.DB) refChecker {
	if d == nil {
		return nil
	}
	return func(ctx context.Context, refs adminconfig.Refs) ([]string, error) {
		var unknown []string
		check := func(q string, ids []string) error {
			if len(ids) == 0 {
				return nil
			}
			rows, err := d.QueryContext(ctx, q, ids)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					return err
				}
				unknown = append(unknown, s)
			}
			return rows.Err()
		}
		if err := check(`SELECT id::text FROM unnest($1::uuid[]) AS t(id) WHERE NOT EXISTS (SELECT 1 FROM users u WHERE u.id = t.id)`, refs.Users); err != nil {
			return nil, err
		}
		if err := check(`SELECT id FROM unnest($1::text[]) AS t(id) WHERE NOT EXISTS (SELECT 1 FROM vehicles v WHERE v.rivian_vehicle_id = t.id)`, refs.Vehicles); err != nil {
			return nil, err
		}
		return unknown, nil
	}
}
