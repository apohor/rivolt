package launchnotice

import (
	"strings"
	"testing"
	"time"
)

func day(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestNewParamsDerivesTheDatesFromTheLaunchDate(t *testing.T) {
	p := NewParams(day("2026-12-01"))
	if p.Launch != "2026-12-01" || p.FoundingEnd != "2027-12-01" || p.TermsEffective != "2026-12-31" {
		t.Errorf("%+v", p)
	}
	if err := p.Check(); err != nil {
		t.Error(err)
	}
	until, err := p.ShowsUntil()
	if err != nil || !until.Equal(day("2027-01-01")) {
		t.Errorf("shows until %v %v, want the end of the Terms day", until, err)
	}
}

func TestParamsCheckRefusesLessThan30DaysOfNotice(t *testing.T) {
	p := NewParams(day("2026-12-01"))
	p.TermsEffective = "2026-12-20"
	if p.Check() == nil {
		t.Error("19 days' notice accepted")
	}
	p.TermsEffective = "soon"
	if p.Check() == nil {
		t.Error("a malformed date accepted")
	}
}

func TestRenderedCopyHasNoPlaceholdersAndStatesTheDates(t *testing.T) {
	p := NewParams(day("2026-12-01"))
	body := RenderEmail(p)
	if tok := Unfilled(body); tok != "" {
		t.Errorf("email still has %q", tok)
	}
	for _, want := range []string{"December 1, 2026", "December 1, 2027", "December 31, 2026", "not affiliated with Rivian", "$34.99", "https://rivolt.dev/terms/2026-10-23", "What the free tier keeps: every drive and charge keeps being recorded;", "shows one vehicle at a time", "Pro shows them all"} {
		if !strings.Contains(body, want) {
			t.Errorf("email is missing %q", want)
		}
	}
	for _, banned := range []string{"free forever", "limited beta", "invite-only", "early access", "Unsubscribe"} {
		if strings.Contains(strings.ToLower(body), strings.ToLower(banned)) {
			t.Errorf("email contains %q", banned)
		}
	}
	in := RenderInApp(p)
	if tok := Unfilled(in.Title + in.Body); tok != "" || !strings.Contains(in.Body, "December 31, 2026") || !strings.Contains(in.Body, "December 1, 2027") || !strings.Contains(in.Body, "one vehicle is shown at a time") || len(in.Links) != 2 {
		t.Errorf("in-app notice: %q %+v", tok, in)
	}
	if Unfilled("hello LAUNCH_DATE") != "LAUNCH_DATE" {
		t.Error("Unfilled misses a placeholder")
	}
}

func TestLaunchCopyIsPlanV6(t *testing.T) {
	launch := RenderEmail(NewParams(day("2026-12-01")))
	free := RenderFoundingEmail(FoundingParams{End: "2027-11-15"})
	for name, body := range map[string]string{"launch": launch, "founding": free} {
		if strings.Contains(body, "90 days") {
			t.Errorf("%s email still says 90 days", name)
		}
	}
	// The founding-end email follows the Pro-only rules (grace, then recording pauses), so it lists no free-tier features.
	if !strings.Contains(launch, "small Now widget") || !strings.Contains(launch, "charging Live Activity") {
		t.Error("launch email lacks the v6 widgets")
	}
	if strings.Contains(free, "small Now widget") || strings.Contains(free, "stay free") {
		t.Error("the founding email lists free-tier features")
	}
	if !strings.Contains(launch, "12 months") {
		t.Error("the launch email lacks the free window")
	}
	if strings.Contains(free, "12 months") || strings.Contains(free, "6 months") {
		t.Error("the founding email names a window length; it differs per account")
	}
	if strings.Contains(launch, "forecast radar") {
		t.Error("the launch email's Pro list names forecast radar, which is not live on prod")
	}
	if !strings.Contains(free, "on the web (sign in first) or in the iPhone app, $3.99 a month or $34.99 a year") || strings.Contains(free, "coming soon") || strings.Contains(free, "no link out") {
		t.Error("the end-of-year email must offer the web and the iPhone app, with no coming-soon or no-link wording")
	}
}
