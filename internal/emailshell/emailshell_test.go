package emailshell

import (
	"html"
	"regexp"
	"strings"
	"testing"
)

var tagRE = regexp.MustCompile(`(?s)<style>.*?</style>|<title>.*?</title>|<br>|<[^>]+>`)

// words is the visible text of an HTML part or a plain-text part, as the sequence of its words.
func words(s string) []string {
	s = strings.ReplaceAll(s, "<br>", " ")
	s = strings.ReplaceAll(s, "</p>", " ")
	s = strings.ReplaceAll(s, "</td>", " ")
	return strings.Fields(html.UnescapeString(tagRE.ReplaceAllString(s, "")))
}

// Strip the mark and wordmark the shell adds, leaving what the text said.
func body(h string) []string {
	w := words(h)
	if len(w) < 2 || w[0] != "ϟ" || w[1] != "Rivolt" {
		return w
	}
	return w[2:]
}

func TestFromTextSaysExactlyTheTextWords(t *testing.T) {
	text := "Hi,\n\nFrom November 16, 2026 there is a free tier & Pro <b>.\nSee https://rivolt.dev/terms. Or (https://rivolt.dev/privacy).\n\nThe Rivolt team\nRivolt is unofficial and not affiliated with Rivian.\n"
	got, want := strings.Join(body(FromText("Subject <x>", text)), " "), strings.Join(strings.Fields(text), " ")
	if got != want {
		t.Fatalf("html words\n%q\ntext words\n%q", got, want)
	}
}

func TestFromTextLinksAndEscapes(t *testing.T) {
	h := FromText("T", "Read https://rivolt.dev/terms/2026-10-23, then <script>alert(1)</script>.\n\nBye")
	if !strings.Contains(h, `<a href="https://rivolt.dev/terms/2026-10-23" `) || !strings.Contains(h, `>https://rivolt.dev/terms/2026-10-23</a>,`) {
		t.Errorf("link or its trailing comma wrong: %s", h)
	}
	if strings.Contains(h, "<script>") || !strings.Contains(h, "&lt;script&gt;") {
		t.Errorf("markup in the text was not escaped: %s", h)
	}
}

func TestShellHasTheMarkTheMetaAndTheCard(t *testing.T) {
	h := FromText("Subject & more", "One\n\nTwo")
	for _, want := range []string{`<meta name="color-scheme" content="dark">`, `max-width:560px`, `#10b981`, `&#991;`, `<title>Subject &amp; more</title>`} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(h, "<img") || strings.Contains(h, "src=") {
		t.Error("the shell must not load anything remote")
	}
}

func TestFromTextCTAButtonAboveFallbackLink(t *testing.T) {
	text := "Hi,\n\nClick this link:\n\n    https://rivolt.dev/signup?t=a&b=1\n\nBye"
	h := FromTextCTA("T", text, "Finish <signup>", "https://rivolt.dev/signup?t=a&b=1")
	btn := strings.Index(h, "Finish &lt;signup&gt;</a>")
	fallback := strings.Index(h, ">https://rivolt.dev/signup?t=a&amp;b=1</a>")
	if btn < 0 || fallback < 0 || btn > fallback {
		t.Fatalf("button must come before the fallback link: %d %d\n%s", btn, fallback, h)
	}
	if strings.Count(h, "background:#10b981;color:#fff") != 1 {
		t.Errorf("want exactly one button")
	}
	for _, bad := range []string{"javascript:alert(1)", "http://rivolt.dev/x not in text"} {
		if h := FromTextCTA("T", text, "Go", bad); strings.Contains(h, "display:inline-block") {
			t.Errorf("button for %q", bad)
		}
	}
	if FromTextCTA("T", text, "", "https://rivolt.dev/signup?t=a&b=1") != FromText("T", text) {
		t.Errorf("empty label must equal FromText")
	}
}

// Every link is the light emerald; the button label must stay white on its emerald fill, so the button carries a class the CSS exempts.
func TestButtonLabelStaysWhite(t *testing.T) {
	h := FromTextCTA("T", "Go: https://rivolt.dev/x", "Go", "https://rivolt.dev/x")
	if !strings.Contains(h, `<a class="rv-btn" href="https://rivolt.dev/x"`) {
		t.Errorf("button lacks rv-btn: %s", h)
	}
	if !strings.Contains(h, "a.rv-btn{color:#fff}") || strings.Index(h, "a.rv-btn{color:#fff}") < strings.Index(h, "a{color:#34d399}") {
		t.Errorf("CSS must exempt rv-btn from the link colour, after the a rule")
	}
}

// The look is dark in clients that ignore <style> (Gmail): the page, the card and the text carry their colours inline, and nothing
// light is left over from the old light theme.
func TestDarkInline(t *testing.T) {
	h := FromText("T", "Hi https://rivolt.dev/x\n\nThe Rivolt team")
	for _, want := range []string{
		`class="rv-page" style="margin:0;padding:24px;background:#0b0f0d;color:#e8ece9`,
		`class="rv-card" style="max-width:560px;margin:0 auto;background:#141a17;color:#e8ece9`,
		`style="color:#34d399">https://rivolt.dev/x</a>`,
		`border-top:1px solid #26302b;color:#9aa6a0`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("missing %q in %s", want, h)
		}
	}
	for _, light := range []string{"background:#fff", "#f6f7f8", "#111", "#666", "#ddd", "#047857", "light dark"} {
		if strings.Contains(h, light) {
			t.Errorf("light-theme colour %q left in the shell", light)
		}
	}
}
