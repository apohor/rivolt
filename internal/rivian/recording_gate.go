package rivian

import (
	"context"
	"errors"
)

// ErrRecordingPaused means the account's Pro-only phase is "paused": its Rivian session is not used, so no request goes out for it
// (docs/PRO_ONLY_MODEL.md section 4). The stored session stays; subscribing lifts the pause.
var ErrRecordingPaused = errors.New("rivian: recording is paused for this account")

// WithRecordingGate installs the per-account pause check: allowed is asked before every request the client would send. nil (the default) means
// no gate. Sign-in, sign-out and the account-delete revoke are never held back (they carry a holder marker): a paused account may still
// connect or disconnect.
func (c *LiveClient) WithRecordingGate(allowed func(ctx context.Context) bool) *LiveClient {
	c.recordingAllowed = allowed
	return c
}

// checkRecording is the gate at every point the client sends a request to Rivian.
func (c *LiveClient) checkRecording(ctx context.Context) error {
	if c.recordingAllowed == nil {
		return nil
	}
	if h, _ := ctx.Value(permitKey{}).(string); h == HolderLogin || h == HolderMFA || h == HolderLogout || h == HolderDeleteRevoke {
		return nil
	}
	if !c.recordingAllowed(ctx) {
		return ErrRecordingPaused
	}
	return nil
}
