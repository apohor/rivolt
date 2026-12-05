package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/signupsource"
)

// signupInfo is the client and source to store on a new account (users.signup_client, signup_source; migration 0130), and whether the
// request creating it was a signup tagged with signupsource.With (OIDC callback, token sign-up). Do Not Track or Global Privacy Control
// on the request stores unknown for both, the same promise the product events keep.
func signupInfo(ctx context.Context) (signupsource.Info, bool) {
	i, tagged := signupsource.From(ctx)
	if DoNotTrack(ctx) {
		i = signupsource.Info{Client: signupsource.Unknown, Source: signupsource.Unknown}
	}
	return i, tagged
}

// SignupObserver, when set (once, at startup, before serving), is told about each account a tagged signup created: main counts it
// (rivolt_funnel_events_total signup_created, rivolt_signups_total by client and source) and writes the funnel log line. The demo
// account is never reported.
var SignupObserver func(ctx context.Context, uid uuid.UUID, info signupsource.Info)

func observeSignup(ctx context.Context, uid uuid.UUID, info signupsource.Info) {
	if deferred, _ := ctx.Value(deferSignupKey{}).(bool); deferred {
		return
	}
	if SignupObserver != nil && uid != UserIDFor(DemoUsername) {
		SignupObserver(ctx, uid, info)
	}
}

type deferSignupKey struct{}

// DeferSignupReport makes the account insert under ctx store the signup's client and source but not report it: the caller reports it
// with ReportSignup once the whole signup has succeeded. The token sign-up uses it because it can still delete the new row (identity
// provider refused the account) and the person then retries with the same token; counting at the insert would count every try.
func DeferSignupReport(ctx context.Context) context.Context {
	return context.WithValue(ctx, deferSignupKey{}, true)
}

// ReportSignup reports a signup DeferSignupReport held back, with the same client and source the insert stored (unknown under Do Not
// Track). Nothing for a ctx that wasn't tagged with signupsource.With.
func ReportSignup(ctx context.Context, uid uuid.UUID) {
	if i, tagged := signupInfo(ctx); tagged {
		observeSignup(context.WithValue(ctx, deferSignupKey{}, false), uid, i)
	}
}

// SignupInfoFor is the client and source an account recorded at signup (for the data export); unknown/unknown when there is no row.
func SignupInfoFor(ctx context.Context, d *sql.DB, uid uuid.UUID) (signupsource.Info, error) {
	i := signupsource.Info{Client: signupsource.Unknown, Source: signupsource.Unknown}
	if d == nil || uid == uuid.Nil {
		return i, nil
	}
	err := d.QueryRowContext(ctx, `SELECT signup_client, signup_source FROM users WHERE id = $1`, uid).Scan(&i.Client, &i.Source)
	if errors.Is(err, sql.ErrNoRows) {
		return signupsource.Info{Client: signupsource.Unknown, Source: signupsource.Unknown}, nil
	}
	return i, err
}
