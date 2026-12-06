package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/adminconfig"
	"github.com/apohor/rivolt/internal/auth"
	"github.com/apohor/rivolt/internal/flags"
)

// fakeConfigStore keeps flag rows in memory with the same version rule as
// flags.Store.SetIfUnchanged.
type fakeConfigStore struct {
	rows   map[string]flags.Row
	writes int
	now    time.Time
}

func newFakeConfigStore() *fakeConfigStore {
	return &fakeConfigStore{rows: map[string]flags.Row{}, now: time.Date(2026, 12, 6, 12, 0, 0, 123456000, time.UTC)}
}

func (f *fakeConfigStore) Rows(_ context.Context, names []string) (map[string]flags.Row, error) {
	out := map[string]flags.Row{}
	for _, n := range names {
		if r, ok := f.rows[n]; ok {
			out[n] = r
		} else {
			out[n] = flags.Row{Name: n, Value: json.RawMessage("{}"), Missing: true}
		}
	}
	return out, nil
}

func (f *fakeConfigStore) SetIfUnchanged(_ context.Context, name string, v json.RawMessage, actor string, ifAt time.Time) (time.Time, error) {
	cur, ok := f.rows[name]
	if (!ok && !ifAt.IsZero()) || (ok && !cur.UpdatedAt.Equal(ifAt)) {
		return time.Time{}, flags.ErrStale
	}
	f.now = f.now.Add(time.Second)
	f.rows[name] = flags.Row{Name: name, Value: v, UpdatedAt: f.now, UpdatedBy: actor}
	f.writes++
	return f.now, nil
}

func putConfig(t *testing.T, store configFlagStore, refs refChecker, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	e, ok := adminconfig.Find(name)
	if !ok {
		t.Fatalf("%s not registered", name)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/admin/config/flags/"+name, strings.NewReader(body))
	req = req.WithContext(auth.WithUser(req.Context(), uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")))
	w := httptest.NewRecorder()
	handleAdminConfigFlagPut(store, refs, e)(w, req)
	return w
}

const cfgUser = "11111111-1111-1111-1111-111111111111"

func TestAdminConfigPut_SavesCanonicalValueWithActor(t *testing.T) {
	st := newFakeConfigStore()
	w := putConfig(t, st, nil, flags.RivianReceiptsName, `{"value":{"users":["`+strings.ToUpper(cfgUser)+`"]},"if_updated_at":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	row := st.rows[flags.RivianReceiptsName]
	if string(row.Value) != `{"users":["`+cfgUser+`"]}` || row.UpdatedBy != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa" {
		t.Fatalf("stored %s by %q", row.Value, row.UpdatedBy)
	}
	var resp struct {
		Item struct {
			UpdatedAt *time.Time `json:"updated_at"`
		} `json:"item"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Item.UpdatedAt == nil || !resp.Item.UpdatedAt.Equal(row.UpdatedAt) {
		t.Fatalf("response carries no new version: %s", w.Body)
	}
}

func TestAdminConfigPut_StaleVersionIs409WithCurrent(t *testing.T) {
	st := newFakeConfigStore()
	if w := putConfig(t, st, nil, flags.SleepSafeName, `{"value":{"vehicles":["01-1"]}}`); w.Code != http.StatusOK {
		t.Fatalf("first write: %d %s", w.Code, w.Body)
	}
	// A second admin still holding "no row" loses.
	w := putConfig(t, st, nil, flags.SleepSafeName, `{"value":{"all":true}}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"01-1"`) {
		t.Fatalf("want 409 with the current value, got %d %s", w.Code, w.Body)
	}
	if st.writes != 1 {
		t.Fatalf("writes %d", st.writes)
	}
	// With the version just read, it goes through.
	at := st.rows[flags.SleepSafeName].UpdatedAt.Format(time.RFC3339Nano)
	if w := putConfig(t, st, nil, flags.SleepSafeName, `{"value":{"all":true},"if_updated_at":"`+at+`"}`); w.Code != http.StatusOK {
		t.Fatalf("write with version: %d %s", w.Code, w.Body)
	}
}

func TestAdminConfigPut_HighRiskNeedsTypedName(t *testing.T) {
	st := newFakeConfigStore()
	for _, confirm := range []string{"", "yes", "inactive account purge"} {
		w := putConfig(t, st, nil, flags.InactiveAccountPurgeName, `{"value":{"all":true},"confirm":"`+confirm+`"}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "confirm_required") {
			t.Fatalf("confirm %q: %d %s", confirm, w.Code, w.Body)
		}
	}
	if st.writes != 0 {
		t.Fatal("refused changes must not write")
	}
	if w := putConfig(t, st, nil, flags.InactiveAccountPurgeName, `{"value":{"dry_run":true},"confirm":"inactive_account_purge"}`); w.Code != http.StatusOK {
		t.Fatalf("confirmed: %d %s", w.Code, w.Body)
	}
}

func TestAdminConfigPut_RefusesBadInput(t *testing.T) {
	st := newFakeConfigStore()
	cases := []string{
		`{"value":{"users":["nope"]}}`,         // not a uuid
		`{"value":{"user":[]}}`,                // typo in the value
		`{"value":{},"if_updated_at":"today"}`, // bad version
		`{"value":{},"extra":1}`,               // typo in the request
		`{}`,                                   // no value
		`not json`,
	}
	for _, b := range cases {
		if w := putConfig(t, st, nil, flags.DCFCAutoNetworkName, b); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", b, w.Code, w.Body)
		}
	}
	if st.writes != 0 {
		t.Fatal("refused changes must not write")
	}
}

func TestAdminConfigPut_UnknownIdsRefused(t *testing.T) {
	st := newFakeConfigStore()
	var asked adminconfig.Refs
	refs := func(_ context.Context, r adminconfig.Refs) ([]string, error) {
		asked = r
		return []string{"01-404"}, nil
	}
	w := putConfig(t, st, refs, flags.WakeSafetyName, `{"value":{"hold_asleep":{"vehicles":["01-404","01-1"]}}}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "01-404") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(asked.Vehicles) != 2 || st.writes != 0 {
		t.Fatalf("asked %+v writes %d", asked, st.writes)
	}
}

func TestAdminConfigGet_ListsRegistryWithVersionsAndMalformed(t *testing.T) {
	st := newFakeConfigStore()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// An unknown key: the code ignores it and reads the rest.
	st.rows[flags.SleepSafeName] = flags.Row{Name: flags.SleepSafeName, Value: json.RawMessage(`{"vehicle":["01-1"]}`), UpdatedAt: at, UpdatedBy: "ops"}
	// On for everyone as the code reads it, with a stray key: must show on, with a warning.
	st.rows[flags.InactiveAccountPurgeName] = flags.Row{Name: flags.InactiveAccountPurgeName, Value: json.RawMessage(`{"all":true,"note":"x"}`), UpdatedAt: at}
	// Doesn't decode: the code reads it as off.
	st.rows[flags.WakeSafetyName] = flags.Row{Name: flags.WakeSafetyName, Value: json.RawMessage(`{"capture_off":"everyone"}`), UpdatedAt: at}
	w := httptest.NewRecorder()
	handleAdminConfigGet(st)(w, httptest.NewRequest(http.MethodGet, "/api/admin/config", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var resp struct {
		Items []struct {
			Name      string     `json:"name"`
			Editable  bool       `json:"editable"`
			Risk      string     `json:"risk"`
			UpdatedAt *time.Time `json:"updated_at"`
			UpdatedBy string     `json:"updated_by"`
			Malformed bool       `json:"malformed"`
			Warnings  []string   `json:"warnings"`
			Effective struct {
				All bool `json:"all"`
			} `json:"effective"`
		} `json:"items"`
		Refresh int `json:"refresh_seconds"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != len(adminconfig.Entries) || resp.Refresh != 10 {
		t.Fatalf("items %d refresh %d", len(resp.Items), resp.Refresh)
	}
	for _, it := range resp.Items {
		switch it.Name {
		case flags.SleepSafeName:
			if it.Malformed || len(it.Warnings) != 1 || !strings.Contains(it.Warnings[0], `"vehicle"`) || it.UpdatedAt == nil || !it.UpdatedAt.Equal(at) || it.UpdatedBy != "ops" {
				t.Fatalf("sleep safe %+v", it)
			}
		case flags.InactiveAccountPurgeName:
			if it.Malformed || !it.Effective.All || len(it.Warnings) != 1 || !strings.Contains(it.Warnings[0], `"note"`) {
				t.Fatalf("purge on for everyone with a stray key must show on, with a warning: %+v", it)
			}
		case flags.WakeSafetyName:
			if !it.Malformed {
				t.Fatalf("undecodable wake safety must read malformed (off): %+v", it)
			}
		case flags.RivianReceiptsName:
			if it.UpdatedAt != nil || it.Malformed || !it.Editable {
				t.Fatalf("no row should read as never set: %+v", it)
			}
		}
	}
}

func TestConfigAuditSpec_BeforeAndAfterAreCounts(t *testing.T) {
	st := newFakeConfigStore()
	st.rows[flags.RivianReceiptsName] = flags.Row{Name: flags.RivianReceiptsName, Value: json.RawMessage(`{"users":["` + cfgUser + `"]}`), UpdatedAt: time.Now()}
	e, _ := adminconfig.Find(flags.RivianReceiptsName)
	spec := configAuditSpec(st, e)
	var body map[string]any
	_ = json.Unmarshal([]byte(`{"value":{"all":true},"if_updated_at":"x"}`), &body)
	d := auditDetails(spec, body)
	for k, v := range spec.beforeCtx(context.Background()) {
		d["before_"+k] = v
	}
	if spec.action != "flag.rivian_receipts" || d["before_users_count"] != 1 || d["before_all"] != false || d["all"] != true || d["users_count"] != 0 {
		t.Fatalf("action %s details %v", spec.action, d)
	}
	for k := range d {
		if strings.Contains(k, "users") && !strings.HasSuffix(k, "_count") {
			t.Fatalf("audit keeps a list: %s", k)
		}
	}
}
