package rivian

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// The cloud probe (HA plan section 10, test 4b): one login, one getUserInfo and one vehicle-state subscription from a datacenter address, with
// nothing but the app's normal calls. It exists to learn whether Rivian challenges or blocks a Linode egress. Rules it enforces itself:
//   - read-only: it calls Login, Vehicles and SubscribeVehicleState and nothing else (no command, no history);
//   - no refresh: the client is built WithoutRefresh, so no a-sess/csrf re-mint happens after login (and there is no u-sess refresh at all);
//   - overlap: the stream stops at a hard 120 s (MaxProbeOverlap) while the lab streams the same truck; there is no way to run longer;
//   - no identifiers: it prints counts, HTTP statuses and close codes, never an id, VIN, email, token or frame content.

// MaxProbeOverlap is how long the probe may stream while the lab streams the same truck (DA, Nov 29).
const MaxProbeOverlap = 2 * time.Minute

// ProbeOptions configure RunProbe. Stream is how long to hold the subscription; it may not exceed MaxProbeOverlap.
type ProbeOptions struct {
	Stream time.Duration
	// ReadLine returns the next line of stdin (the OTP prompt); the email and password are read by the caller.
	ReadOTP func() (string, error)
	Out     io.Writer
	Version string

	// Test seams: the gateway and WebSocket endpoints, and the HTTP client (nil: the defaults).
	Endpoint   string
	WSEndpoint string
	HTTP       *http.Client
}

// ProbeReport is what the probe found; Print writes it without any identifier.
type ProbeReport struct {
	mu         sync.Mutex
	Calls      []string // "step: METHOD host/path -> status"
	Challenge  string   // "", "otp", "captcha"
	Vehicles   int
	Frames     int
	CloseCodes map[int]int
	Result     string // "ok" or the failing step with a short reason
}

// statusRecorder wraps a transport and records the status of every HTTP call under the current step.
type statusRecorder struct {
	base http.RoundTripper
	rep  *ProbeReport
	step *string
}

func (s *statusRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(r)
	s.rep.mu.Lock()
	defer s.rep.mu.Unlock()
	if err != nil {
		s.rep.Calls = append(s.rep.Calls, fmt.Sprintf("%s: %s %s%s -> transport error", *s.step, r.Method, r.URL.Host, r.URL.Path))
		return resp, err
	}
	s.rep.Calls = append(s.rep.Calls, fmt.Sprintf("%s: %s %s%s -> %d", *s.step, r.Method, r.URL.Host, r.URL.Path, resp.StatusCode))
	return resp, err
}

// RunProbe logs in with email and password (asking ReadOTP when Rivian demands a code), lists the vehicles, subscribes to the first one for
// opts.Stream and closes. It returns the report, and an error only for a misuse of the options.
func RunProbe(ctx context.Context, email, password string, opts ProbeOptions) (*ProbeReport, error) {
	if opts.Stream <= 0 {
		return nil, errors.New("probe: stream duration must be positive")
	}
	if opts.Stream > MaxProbeOverlap {
		return nil, fmt.Errorf("probe: a stream over %s is refused (the lab streams this truck at the same time)", MaxProbeOverlap)
	}
	rep := &ProbeReport{CloseCodes: map[int]int{}}
	step := "login"
	c := NewLive().WithoutRefresh().WithCloseCodeObserver(func(code int) {
		rep.mu.Lock()
		rep.CloseCodes[code]++
		rep.mu.Unlock()
	})
	if opts.Version != "" {
		c.WithRivoltVersion(opts.Version)
	}
	if opts.Endpoint != "" {
		c.WithEndpoint(opts.Endpoint)
	}
	base := opts.HTTP
	if base == nil {
		base = c.httpClient
	}
	rec := &http.Client{Timeout: base.Timeout, Transport: &statusRecorder{base: transportOf(base), rep: rep, step: &step}}
	c.WithHTTPClient(rec)
	if opts.WSEndpoint != "" {
		c.WithWSEndpoint(opts.WSEndpoint, nil)
	}

	err := c.Login(ctx, Credentials{Email: email, Password: password})
	if errors.Is(err, ErrMFARequired) {
		rep.Challenge = "otp"
		step = "login-otp"
		var otp string
		if opts.ReadOTP == nil {
			rep.Result = "login: an OTP is required and no OTP reader was given"
			return rep, nil
		}
		if otp, err = opts.ReadOTP(); err != nil {
			rep.Result = "login: could not read the OTP"
			return rep, nil
		}
		err = c.Login(ctx, Credentials{Email: email, OTP: strings.TrimSpace(otp)})
	}
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "captcha") {
			rep.Challenge = "captcha"
		}
		rep.Result = "login failed: " + scrub(err.Error(), email, password)
		return rep, nil
	}

	step = "getUserInfo"
	vs, err := c.Vehicles(ctx)
	if err != nil {
		rep.Result = "getUserInfo failed: " + scrub(err.Error(), email, password)
		return rep, nil
	}
	rep.Vehicles = len(vs)
	if len(vs) == 0 {
		rep.Result = "getUserInfo: no vehicle on the account"
		return rep, nil
	}

	step = "subscribe"
	sctx, cancel := context.WithTimeout(ctx, opts.Stream)
	defer cancel()
	err = c.SubscribeVehicleState(sctx, vs[0].ID, func(*State) {
		rep.mu.Lock()
		rep.Frames++
		rep.mu.Unlock()
	})
	switch {
	case err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		rep.Result = "ok"
	default:
		rep.Result = "subscribe ended: " + scrub(err.Error(), email, password)
	}
	return rep, nil
}

// transportOf returns the client's transport, or the default one.
func transportOf(h *http.Client) http.RoundTripper {
	if h != nil && h.Transport != nil {
		return h.Transport
	}
	return http.DefaultTransport
}

// scrub removes the credentials and any long token-like word from an error text before it is printed.
func scrub(s string, secrets ...string) string {
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "[redacted]")
		}
	}
	words := strings.Fields(s)
	for i, w := range words {
		if len(w) >= 24 {
			words[i] = "[long-token-redacted]"
		}
	}
	out := strings.Join(words, " ")
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

// Print writes the report: statuses, challenge, counts, close codes and the verdict. No identifier, no frame content.
func (r *ProbeReport) Print(w io.Writer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.Calls {
		fmt.Fprintln(w, "call", l)
	}
	ch := r.Challenge
	if ch == "" {
		ch = "none"
	}
	fmt.Fprintln(w, "challenge:", ch)
	fmt.Fprintln(w, "vehicles on the account:", r.Vehicles)
	fmt.Fprintln(w, "frames received:", r.Frames)
	codes := make([]int, 0, len(r.CloseCodes))
	for c := range r.CloseCodes {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	if len(codes) == 0 {
		fmt.Fprintln(w, "close codes: none seen")
	}
	for _, c := range codes {
		fmt.Fprintf(w, "close code %d: %d time(s)\n", c, r.CloseCodes[c])
	}
	fmt.Fprintln(w, "result:", r.Result)
}

// ReadLineFrom returns a reader of one trimmed line from br each call (stdin).
func ReadLineFrom(br *bufio.Reader) func() (string, error) {
	return func() (string, error) {
		s, err := br.ReadString('\n')
		if err != nil && s == "" {
			return "", err
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
}
