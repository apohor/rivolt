package billingmail

import (
	"encoding/json"
	"strconv"

	"github.com/apohor/rivolt/internal/emailshell"
	"github.com/apohor/rivolt/internal/launchnotice"
)

// The Pro-only model's two service emails (docs/PRO_ONLY_MODEL.md, section 5): the trial-ending email, once, when the trial has 7 days or
// fewer left, and the paused email, once, when recording pauses. The opening line of each is the banner's text, word for word, so the
// email, the web banner and the iPhone banner say the same thing.

// TrialEndingParams is what the trial-ending email states (stored with its notice row).
type TrialEndingParams struct {
	DaysLeft  int    `json:"days_left"`  // UTC calendar days to the trial's end (CalendarDaysLeft): 0 to TrialEndingDays
	TrialEnds string `json:"trial_ends"` // YYYY-MM-DD
	GraceDays int    `json:"grace_days"` // the grace after the trial, in days
	GraceEnds string `json:"grace_ends"` // YYYY-MM-DD: recording pauses after this day unless the account subscribes
}

// PausedParams is what the paused email states.
type PausedParams struct {
	Since string `json:"since"` // YYYY-MM-DD: the day recording paused
}

// subscribeLine is how to subscribe, the same words as the founding-year-end email.
const subscribeLine = "on your Plan card on the web (sign in first) or in the iPhone app, $3.99 a month or $34.99 a year: " + launchnotice.PlanURL

// endsIn is "in 5 days", "in 1 day" or "today", as the web banner says it.
func endsIn(n int) string {
	if n <= 0 {
		return "today"
	}
	return "in " + plural(n, "day")
}

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + one + "s"
}

// TrialEndingSubject is the subject of the trial-ending email.
func TrialEndingSubject(p TrialEndingParams) string {
	return "Your Rivolt Pro trial ends on " + longDate(p.TrialEnds)
}

// RenderTrialEnding is the trial-ending email: how many days are left, what happens next (the grace, then recording pauses, nothing is
// deleted, the export stays free) and where to subscribe. Paragraphs are single lines, for the mail client to wrap.
func RenderTrialEnding(p TrialEndingParams) string {
	return "Hi,\n\nYour Pro trial ends " + endsIn(p.DaysLeft) + ". Subscribe to keep recording your truck.\n\n" +
		"Your trial ends on " + longDate(p.TrialEnds) + ". After that, Pro stays on for " + plural(p.GraceDays, "more day") + ", until " + longDate(p.GraceEnds) +
		". Then recording pauses until you subscribe. Your history is kept: nothing is deleted, subscribing resumes recording and everything shows again, and the full export of everything stays free.\n\n" +
		"Subscribe " + subscribeLine + "\n" +
		"Export everything any time: " + launchnotice.ExportURL + "\n" +
		footer
}

// PausedSubject is the subject of the paused email.
func PausedSubject(PausedParams) string { return "Recording is paused on your Rivolt account" }

// RenderPaused is the paused email: recording stopped, the history is kept, subscribing resumes it, and the export stays free.
func RenderPaused(p PausedParams) string {
	return "Hi,\n\nRecording is paused. Your history is kept; subscribe and recording resumes and everything shows again.\n\n" +
		"Since " + longDate(p.Since) + ", Rivolt has not recorded your truck's drives and charges, because your account has no Rivolt Pro plan. Nothing is deleted.\n\n" +
		"To resume recording, subscribe " + subscribeLine + "\n" +
		"Export everything any time, free: " + launchnotice.ExportURL + "\n" +
		footer
}

// RenderTrialEndingHTML and RenderPausedHTML are the HTML parts: the plain text, word for word, in the shared Rivolt email shell.
func RenderTrialEndingHTML(p TrialEndingParams) string {
	return emailshell.FromText(TrialEndingSubject(p), RenderTrialEnding(p))
}

func RenderPausedHTML(p PausedParams) string {
	return emailshell.FromText(PausedSubject(p), RenderPaused(p))
}

// renderPlan decodes a claimed plan email's params and renders it (subject, text, HTML).
func renderPlan(kind string, raw json.RawMessage) (subject, text, html string, ok bool) {
	switch kind {
	case KindTrialEnding:
		var p TrialEndingParams
		if json.Unmarshal(raw, &p) != nil || p.DaysLeft < 0 || p.TrialEnds == "" || p.GraceEnds == "" || p.GraceDays < 1 {
			return "", "", "", false
		}
		return TrialEndingSubject(p), RenderTrialEnding(p), RenderTrialEndingHTML(p), true
	case KindPaused:
		var p PausedParams
		if json.Unmarshal(raw, &p) != nil || p.Since == "" {
			return "", "", "", false
		}
		return PausedSubject(p), RenderPaused(p), RenderPausedHTML(p), true
	}
	return "", "", "", false
}
