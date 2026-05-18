// Package parser implements the w_popularity instagram adapter.
//
// Strategy:
//
//	primary:  best-effort public HTML scrape — Instagram serves a meta
//	          description like "46 Followers, 226 Following, 7 Posts - …"
//	          on public profiles, even without cookies. We regex those
//	          three numbers out of the og:description / description meta.
//	fallback: camoufox via CDP (skeleton only — not yet wired). In
//	          production Instagram aggressively blocks logged-out HTTP
//	          scraping; the realistic primary path is camoufox + cookies.
//
// FetchRecentPosts returns (nil, nil) on the logged-out path because
// Instagram blocks media listings for guests.
package parser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	shared "github.com/suenot/w-popularity-shared"
)

const (
	defaultTimeout = 15 * time.Second
	defaultUA      = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15"
	baseURL        = "https://www.instagram.com"
)

// Config controls runtime behaviour.
type Config struct {
	// HTTPTimeout caps every outbound call. Defaults to 15s.
	HTTPTimeout time.Duration
	// UserAgent overrides the default UA string used for HTML requests.
	UserAgent string
	// CamoufoxURL is the CDP endpoint of a running camoufox instance
	// (e.g. "http://camoufox:3000"). When empty, the camoufox fallback
	// is disabled and ErrAuth is returned for logged-out walls.
	CamoufoxURL string
	// HTTPClient overrides the default *http.Client. Mainly useful in tests
	// for routing requests to an httptest.Server.
	HTTPClient *http.Client
	// BaseURL overrides https://www.instagram.com. Test hook.
	BaseURL string
}

// New constructs an Instagram parser.
func New(cfg Config) *InstagramParser {
	if cfg.HTTPTimeout <= 0 {
		cfg.HTTPTimeout = defaultTimeout
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = defaultUA
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = baseURL
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: cfg.HTTPTimeout}
	}
	return &InstagramParser{cfg: cfg}
}

// InstagramParser is the shared.Parser implementation for Instagram.
type InstagramParser struct{ cfg Config }

// Platform returns shared.PlatformInstagram.
func (p *InstagramParser) Platform() shared.Platform { return shared.PlatformInstagram }

// FetchChannel attempts the public-HTML primary path, then falls back to the
// camoufox skeleton if configured.
func (p *InstagramParser) FetchChannel(ctx context.Context, handle string) (shared.ChannelSnapshot, error) {
	handle = strings.TrimPrefix(strings.TrimSpace(handle), "@")
	if handle == "" {
		return shared.ChannelSnapshot{}, fmt.Errorf("instagram: empty handle")
	}

	profileURL := fmt.Sprintf("%s/%s/", strings.TrimRight(p.cfg.BaseURL, "/"), handle)

	body, err := p.fetchPublicHTML(ctx, profileURL)
	if err != nil {
		// If the public path returned an auth wall, try camoufox.
		if errors.Is(err, shared.ErrAuth) {
			if _, ferr := p.fetchViaCamoufox(ctx, profileURL); ferr != nil {
				return shared.ChannelSnapshot{
					Platform:  shared.PlatformInstagram,
					Handle:    handle,
					URL:       profileURL,
					FetchedAt: time.Now().UTC(),
				}, fmt.Errorf("instagram: %w (camoufox: %v)", shared.ErrAuth, ferr)
			}
			// Real camoufox path not implemented yet — treat as auth error.
			return shared.ChannelSnapshot{
				Platform:  shared.PlatformInstagram,
				Handle:    handle,
				URL:       profileURL,
				FetchedAt: time.Now().UTC(),
			}, fmt.Errorf("instagram: %w (camoufox path not yet implemented)", shared.ErrAuth)
		}
		return shared.ChannelSnapshot{}, err
	}

	snap, perr := parseProfileHTML(body)
	if perr != nil {
		return shared.ChannelSnapshot{
			Platform:  shared.PlatformInstagram,
			Handle:    handle,
			URL:       profileURL,
			FetchedAt: time.Now().UTC(),
		}, fmt.Errorf("instagram: %w (Instagram requires camoufox + cookies)", shared.ErrAuth)
	}

	snap.Platform = shared.PlatformInstagram
	snap.Handle = handle
	snap.URL = profileURL
	snap.FetchedAt = time.Now().UTC()
	return snap, nil
}

// FetchRecentPosts returns (nil, nil) for the logged-out path — Instagram
// blocks media listings for guests.
func (p *InstagramParser) FetchRecentPosts(ctx context.Context, handle string, since time.Time) ([]shared.PostSnapshot, error) {
	return nil, nil
}

// fetchPublicHTML performs the realistic-browser-UA GET and maps response
// statuses to sentinel errors.
func (p *InstagramParser) fetchPublicHTML(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("instagram: build request: %w", err)
	}
	req.Header.Set("User-Agent", p.cfg.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	// Disable auto-following login redirects so we can detect them.
	client := p.cfg.HTTPClient
	noRedirect := *client
	noRedirect.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if strings.Contains(req.URL.Path, "/accounts/login") {
			return http.ErrUseLastResponse
		}
		return nil
	}

	resp, err := noRedirect.Do(req)
	if err != nil {
		return nil, fmt.Errorf("instagram: http: %w", err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("instagram: %w", shared.ErrNotFound)
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("instagram: %w", shared.ErrRateLimited)
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		loc := resp.Header.Get("Location")
		if strings.Contains(loc, "/accounts/login") {
			return nil, fmt.Errorf("instagram: login redirect: %w", shared.ErrAuth)
		}
		return nil, fmt.Errorf("instagram: unexpected redirect to %q", loc)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("instagram: unexpected status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("instagram: read body: %w", err)
	}

	// Even with 200 OK, the body may be a login-wall stub. If we find the
	// login marker AND we cannot find the counts meta later, callers will
	// convert to ErrAuth. Here we surface the body verbatim; parsing is
	// done by parseProfileHTML.
	if isLoginWall(body) {
		return nil, fmt.Errorf("instagram: login wall: %w", shared.ErrAuth)
	}
	return body, nil
}

// fetchViaCamoufox is a stub for the future camoufox CDP path.
func (p *InstagramParser) fetchViaCamoufox(ctx context.Context, url string) ([]byte, error) {
	if p.cfg.CamoufoxURL == "" {
		return nil, errors.New("camoufox not configured")
	}
	// TODO: wire real CDP client (chromedp or raw devtools) once
	// camoufox endpoint is available in the deployment.
	return nil, errors.New("camoufox path not yet implemented")
}

// --- HTML parsing helpers -------------------------------------------------

var (
	// metaDescRe matches either <meta name="description" content="..."> or
	// <meta property="og:description" content="...">. Instagram emits the
	// counts in og:description for public profiles.
	metaDescRe = regexp.MustCompile(`(?is)<meta\s+(?:name="description"|property="og:description")\s+content="([^"]+)"`)

	// metaTitleRe matches <meta property="og:title" content="...">.
	metaTitleRe = regexp.MustCompile(`(?is)<meta\s+property="og:title"\s+content="([^"]+)"`)

	// countsRe extracts "<num> Followers, <num> Following, <num> Posts".
	// Numbers may include commas, dots and a K/M/B suffix.
	countsRe = regexp.MustCompile(`(?i)([0-9][0-9.,]*\s*[KMB]?)\s+Followers,\s+([0-9][0-9.,]*\s*[KMB]?)\s+Following,\s+([0-9][0-9.,]*\s*[KMB]?)\s+Posts`)
)

// parseProfileHTML extracts a ChannelSnapshot from the Instagram profile HTML.
// Returns an error if the counts meta is absent — caller maps that to ErrAuth.
func parseProfileHTML(body []byte) (shared.ChannelSnapshot, error) {
	s := string(body)

	descMatch := metaDescRe.FindStringSubmatch(s)
	if len(descMatch) < 2 {
		return shared.ChannelSnapshot{}, errors.New("description meta missing")
	}
	desc := htmlUnescape(descMatch[1])

	m := countsRe.FindStringSubmatch(desc)
	if len(m) < 4 {
		return shared.ChannelSnapshot{}, errors.New("counts pattern not in description")
	}

	followers, err := parseShortNumber(m[1])
	if err != nil {
		return shared.ChannelSnapshot{}, fmt.Errorf("followers: %w", err)
	}
	posts, err := parseShortNumber(m[3])
	if err != nil {
		return shared.ChannelSnapshot{}, fmt.Errorf("posts: %w", err)
	}

	raw := map[string]interface{}{
		"og_description": desc,
	}
	if t := metaTitleRe.FindStringSubmatch(s); len(t) >= 2 {
		raw["og_title"] = htmlUnescape(t[1])
	}

	return shared.ChannelSnapshot{
		Followers:  followers,
		PostsCount: posts,
		Raw:        raw,
	}, nil
}

// isLoginWall returns true when the body looks like Instagram's logged-out
// stub with no profile data. We treat a redirect target hint in the HTML as
// the signal.
func isLoginWall(body []byte) bool {
	s := string(body)
	if !strings.Contains(s, "/accounts/login") {
		return false
	}
	// A full profile page also contains "/accounts/login" links in the
	// nav, so additionally require the counts meta to be absent.
	if metaDescRe.MatchString(s) && countsRe.MatchString(s) {
		return false
	}
	// If counts meta is missing but the page advertises login, call it a wall.
	return !countsRe.MatchString(s)
}

// parseShortNumber accepts "1,234", "1.2M", "100K", "87" and returns int64.
func parseShortNumber(in string) (int64, error) {
	s := strings.TrimSpace(in)
	if s == "" {
		return 0, errors.New("empty number")
	}
	var mult float64 = 1
	last := s[len(s)-1]
	switch last {
	case 'K', 'k':
		mult = 1_000
		s = strings.TrimSpace(s[:len(s)-1])
	case 'M', 'm':
		mult = 1_000_000
		s = strings.TrimSpace(s[:len(s)-1])
	case 'B', 'b':
		mult = 1_000_000_000
		s = strings.TrimSpace(s[:len(s)-1])
	}
	// If a multiplier is in play the number is typically decimal ("1.2M");
	// otherwise it's a thousands-separated integer ("50,234"). Strip commas
	// unconditionally — they are never decimal separators in Instagram's
	// English locale output.
	s = strings.ReplaceAll(s, ",", "")
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("parse %q: %w", in, err)
	}
	return int64(f * mult), nil
}

// htmlUnescape decodes the handful of entities Instagram emits in meta tags.
func htmlUnescape(s string) string {
	r := strings.NewReplacer(
		"&amp;", "&",
		"&quot;", `"`,
		"&#34;", `"`,
		"&#x22;", `"`,
		"&#39;", "'",
		"&#x27;", "'",
		"&#064;", "@",
		"&#x40;", "@",
		"&#x2022;", "•",
		"&lt;", "<",
		"&gt;", ">",
	)
	return r.Replace(s)
}
