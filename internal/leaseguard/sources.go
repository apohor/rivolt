package leaseguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	// FenceTTL is the host fencer's age limit (TTL_FENCE_S): a record older than this no longer shows a live lease, and a handover or cloud reply
	// younger than this fences at once.
	FenceTTL = 40 * time.Second
	// BreakGlassBound is how long a break-glass answer is reused: short, because the override can be lifted at any time.
	BreakGlassBound = 10 * time.Second
	// CloudBound is the fixed bound of a cloud-held answer: a cloud holder has no TTL. The arbiter refuses /return until cloud_fenced_at + 35 s.
	CloudBound = 30 * time.Second
	// FetchTimeout is the per-source request timeout.
	FetchTimeout = time.Second
)

// Agent is one NUC's /age answer (nodes/lease/rivolt-lease-age). Pointers tell a missing field from a zero one.
type Agent struct {
	AgeMS      *int64  `json:"age_ms"`
	Holder     *string `json:"holder"`
	ReplyAgeMS *int64  `json:"reply_age_ms"`
	BreakGlass *bool   `json:"breakglass"`
	Fenced     *bool   `json:"fenced"`
}

// valid: an answer with a missing or mistyped field is not an answer (the fencer's rule for malformed records).
func (a Agent) valid() bool {
	return a.AgeMS != nil && a.Holder != nil && a.ReplyAgeMS != nil && a.BreakGlass != nil && a.Fenced != nil
}

// LabVerdict is the host fencer's rule, inverted, over the answering NUCs (nil entries did not answer). One rule for every pod, so pods agree.
// Held iff: at least one answering NUC has a young record with holder lab (or break-glass is on somewhere), no answering NUC is fenced, and no
// answering NUC has a fresh handover or cloud reply. Nobody answering is not held.
func LabVerdict(answers []*Agent) Verdict {
	var young *Agent
	anyBG := false
	n := 0
	for _, a := range answers {
		if a == nil || !a.valid() {
			continue
		}
		n++
		if *a.Fenced {
			return Verdict{}
		}
		if *a.ReplyAgeMS >= 0 && time.Duration(*a.ReplyAgeMS)*time.Millisecond <= FenceTTL && (*a.Holder == "handover" || *a.Holder == "cloud") {
			return Verdict{}
		}
		if *a.BreakGlass {
			anyBG = true
		}
		if *a.AgeMS >= 0 && time.Duration(*a.AgeMS)*time.Millisecond < FenceTTL && *a.Holder == "lab" {
			if young == nil || *a.AgeMS < *young.AgeMS {
				young = a
			}
		}
	}
	if n == 0 {
		return Verdict{}
	}
	if young != nil {
		return Verdict{Held: true, Bound: FenceTTL - time.Duration(*young.AgeMS)*time.Millisecond}
	}
	if anyBG {
		return Verdict{Held: true, BreakGlass: true, Bound: BreakGlassBound}
	}
	return Verdict{}
}

// State is the arbiter's GET /state (cloudflare/lease/src/logic.js).
type State struct {
	Holder      *string `json:"holder"`
	CloudFenced *bool   `json:"cloud_fenced"`
}

// CloudVerdict: a cloud holder has no TTL (expires_in_ms stays 0 and is not used). Held iff holder is cloud and cloud_fenced is false; a missing
// field is not an answer (the caller treats it as a failed refresh via the error from Fetch).
func CloudVerdict(s State) (Verdict, error) {
	if s.Holder == nil || s.CloudFenced == nil {
		return Verdict{}, errors.New("leaseguard: /state is missing holder or cloud_fenced")
	}
	if *s.Holder == "cloud" && !*s.CloudFenced {
		return Verdict{Held: true, Bound: CloudBound}, nil
	}
	return Verdict{}, nil
}

// LabSource reads every NUC agent in parallel.
type LabSource struct {
	URLs   []string // http://<nuc>:9418/age
	Client *http.Client
}

func (s *LabSource) Fetch(ctx context.Context) (Verdict, error) {
	c := s.Client
	if c == nil {
		c = &http.Client{}
	}
	out := make([]*Agent, len(s.URLs))
	var wg sync.WaitGroup
	for i, u := range s.URLs {
		wg.Add(1)
		go func(i int, u string) {
			defer wg.Done()
			var a Agent
			if getJSON(ctx, c, u, "", &a) == nil {
				out[i] = &a
			}
		}(i, u)
	}
	wg.Wait()
	// Nobody answering is a failed refresh, not an answer: the last good verdict stays until its bound (at most 40 s), so a blip of this pod's
	// own network does not flip the site, and a real loss of the lease still ends at the bound.
	answered := 0
	for _, a := range out {
		if a != nil && a.valid() {
			answered++
		}
	}
	if answered == 0 {
		return Verdict{}, errors.New("leaseguard: no NUC agent answered")
	}
	return LabVerdict(out), nil
}

// CloudSource reads the arbiter's /state with the read token.
type CloudSource struct {
	URL    string // https://<arbiter>/state
	Token  string
	Client *http.Client
}

func (s *CloudSource) Fetch(ctx context.Context) (Verdict, error) {
	c := s.Client
	if c == nil {
		c = &http.Client{}
	}
	var st State
	if err := getJSON(ctx, c, s.URL, s.Token, &st); err != nil {
		return Verdict{}, err
	}
	return CloudVerdict(st)
}

func getJSON(ctx context.Context, c *http.Client, url, token string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("leaseguard: %s: status %d", url, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(into)
}
