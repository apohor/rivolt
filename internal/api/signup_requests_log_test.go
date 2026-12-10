package api

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apohor/rivolt/internal/signuprequests"
)

// errDriver fails every query with an error that echoes the bound
// email, like a database unique-violation or a driver message would.
type errDriver struct{}

func (errDriver) Open(string) (driver.Conn, error) { return errConn{}, nil }

type errConn struct{}

func (errConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (errConn) Close() error                        { return nil }
func (errConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (errConn) QueryContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	return nil, errors.New("insert failed for " + args[0].Value.(string))
}

func init() { sql.Register("signup-err-driver", errDriver{}) }

func TestSignupRequestCreateLogsNoEmail(t *testing.T) {
	d, err := sql.Open("signup-err-driver", "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	h := handleSignupRequestCreate(signuprequests.New(d), nil, logger, nil, "")

	req := httptest.NewRequest(http.MethodPost, "/api/signup/request",
		strings.NewReader(`{"email":"john.smith+qa@gmail.com"}`))
	rec := httptest.NewRecorder()
	h(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	out := buf.String()
	if !strings.Contains(out, "signup request create failed") {
		t.Fatalf("expected warn line, got %q", out)
	}
	for _, bad := range []string{"@", "john", "smith"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaked %q: %s", bad, out)
		}
	}
}

// The new-signup email links admins to the waiting list where it is served: the admin site when it runs apart
// (RIVOLT_ADMIN_URL), else this install's own /admin, and nowhere when the admin is split off and no admin URL is set
// (the public site's /admin answers 404).
func TestSignupReviewURL(t *testing.T) {
	for _, c := range []struct {
		base, admin string
		disabled    bool
		want        string
	}{
		{"https://rivolt.dev", "https://admin.rivolt.dev/", true, "https://admin.rivolt.dev/admin/signups"},
		{"https://rivolt.dev", "", true, ""},
		{"https://home.example/", "", false, "https://home.example/admin/signups"},
		{"", "", false, ""},
		{"https://preview.rivolt.dev", " https://admin-preview.rivolt.dev ", true, "https://admin-preview.rivolt.dev/admin/signups"},
		{"https://rivolt.dev", "https://admin.rivolt.dev/admin", true, "https://admin.rivolt.dev/admin/signups"},
		{"https://rivolt.dev", "https://admin.rivolt.dev/admin/", true, "https://admin.rivolt.dev/admin/signups"},
	} {
		if got := signupReviewURL(c.base, c.admin, c.disabled); got != c.want {
			t.Errorf("signupReviewURL(%q, %q, %v) = %q, want %q", c.base, c.admin, c.disabled, got, c.want)
		}
	}
}
