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
	if SignupObserver != nil && uid != UserIDFor(DemoUsername) {
		SignupObserver(ctx, uid, info)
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
