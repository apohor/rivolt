package api

import (
	"testing"

	"github.com/apohor/rivolt/internal/signupsource"
)

// The OIDC callback knows a sign-in started in the iPhone app by its return path, so the two names must stay the same path.
func TestAppFinishPathMatchesSignupSource(t *testing.T) {
	if appFinishPath != signupsource.AppFinishPath {
		t.Fatalf("appFinishPath %q != signupsource.AppFinishPath %q", appFinishPath, signupsource.AppFinishPath)
	}
}
