package parser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	shared "github.com/suenot/w-popularity-shared"
)

// rewriteTransport rewrites every outbound request to point at the test
// server, while preserving the original path so the parser can pretend
// it is talking to https://www.instagram.com.
type rewriteTransport struct{ target *url.URL }

func (rt *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req2 := req.Clone(req.Context())
	req2.URL.Scheme = rt.target.Scheme
	req2.URL.Host = rt.target.Host
	req2.Host = rt.target.Host
	return http.DefaultTransport.RoundTrip(req2)
}

func newTestParser(t *testing.T, handler http.Handler) (*InstagramParser, func()) {
	t.Helper()
	srv := httptest.NewServer(handler)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse test server url: %v", err)
	}
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &rewriteTransport{target: u},
	}
	p := New(Config{
		HTTPClient: client,
		BaseURL:    "https://www.instagram.com",
	})
	return p, srv.Close
}

func metaPage(desc string) string {
	return fmt.Sprintf(`<!doctype html><html><head>
<meta property="og:title" content="Test User (&#064;test) &#x2022; Instagram photos and videos" />
<meta property="og:description" content="%s" />
</head><body><a href="/accounts/login/">log in</a></body></html>`, desc)
}

func TestPlatform(t *testing.T) {
	p := New(Config{})
	if p.Platform() != shared.PlatformInstagram {
		t.Fatalf("platform mismatch: %s", p.Platform())
	}
}

func TestFetchChannel_HappyPath(t *testing.T) {
	body := metaPage("50,234 Followers, 1,200 Following, 87 Posts - See Instagram photos and videos from Test User (&#064;test)")
	p, cleanup := newTestParser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/test/" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(body))
	}))
	defer cleanup()

	snap, err := p.FetchChannel(context.Background(), "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap.Followers != 50234 {
		t.Errorf("followers: want 50234 got %d", snap.Followers)
	}
	if snap.PostsCount != 87 {
		t.Errorf("posts: want 87 got %d", snap.PostsCount)
	}
	if snap.Handle != "test" {
		t.Errorf("handle: want test got %q", snap.Handle)
	}
	if snap.Platform != shared.PlatformInstagram {
		t.Errorf("platform mismatch: %s", snap.Platform)
	}
	if snap.URL != "https://www.instagram.com/test/" {
		t.Errorf("url: %q", snap.URL)
	}
}

func TestFetchChannel_KMSuffix(t *testing.T) {
	body := metaPage("1.2M Followers, 100 Following, 50 Posts - foo")
	p, cleanup := newTestParser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer cleanup()

	snap, err := p.FetchChannel(context.Background(), "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap.Followers != 1_200_000 {
		t.Errorf("followers: want 1200000 got %d", snap.Followers)
	}
	if snap.PostsCount != 50 {
		t.Errorf("posts: want 50 got %d", snap.PostsCount)
	}
}

func TestFetchChannel_LoginWallReturnsErrAuth(t *testing.T) {
	// HTML with no description meta and a login link → looks like a wall.
	body := `<!doctype html><html><head><title>Instagram</title></head>
<body><a href="/accounts/login/?next=%2Ftest%2F">log in</a></body></html>`
	p, cleanup := newTestParser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer cleanup()

	_, err := p.FetchChannel(context.Background(), "test")
	if !errors.Is(err, shared.ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
	if !strings.Contains(err.Error(), "camoufox") {
		t.Errorf("expected camoufox hint in error, got: %v", err)
	}
}

func TestFetchChannel_MissingDescriptionReturnsErrAuth(t *testing.T) {
	// 200 OK page with no description meta and no login marker — still
	// can't extract counts, so callers must treat as auth-needed.
	body := `<!doctype html><html><head><meta property="og:title" content="x"/></head><body>hi</body></html>`
	p, cleanup := newTestParser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer cleanup()

	_, err := p.FetchChannel(context.Background(), "test")
	if !errors.Is(err, shared.ErrAuth) {
		t.Fatalf("want ErrAuth, got %v", err)
	}
}

func TestFetchChannel_404(t *testing.T) {
	p, cleanup := newTestParser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("not found"))
	}))
	defer cleanup()

	_, err := p.FetchChannel(context.Background(), "nope")
	if !errors.Is(err, shared.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestFetchChannel_429(t *testing.T) {
	p, cleanup := newTestParser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer cleanup()

	_, err := p.FetchChannel(context.Background(), "x")
	if !errors.Is(err, shared.ErrRateLimited) {
		t.Fatalf("want ErrRateLimited, got %v", err)
	}
}

func TestFetchChannel_EmptyHandle(t *testing.T) {
	p := New(Config{})
	_, err := p.FetchChannel(context.Background(), "  ")
	if err == nil {
		t.Fatal("expected error for empty handle")
	}
}

func TestFetchChannel_StripsAtPrefix(t *testing.T) {
	body := metaPage("10 Followers, 5 Following, 1 Posts - x")
	p, cleanup := newTestParser(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/foo/" {
			t.Errorf("expected /foo/ got %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer cleanup()

	snap, err := p.FetchChannel(context.Background(), "@foo")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if snap.Handle != "foo" {
		t.Errorf("handle: got %q", snap.Handle)
	}
}

func TestFetchRecentPosts_ReturnsNilNil(t *testing.T) {
	p := New(Config{})
	posts, err := p.FetchRecentPosts(context.Background(), "x", time.Now())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if posts != nil {
		t.Fatalf("expected nil posts, got %v", posts)
	}
}

func TestParseShortNumber(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"87", 87},
		{"50,234", 50234},
		{"1,200,000", 1200000},
		{"1.2M", 1_200_000},
		{"100K", 100_000},
		{"3.5B", 3_500_000_000},
	}
	for _, c := range cases {
		got, err := parseShortNumber(c.in)
		if err != nil {
			t.Errorf("parseShortNumber(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("parseShortNumber(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestFetchViaCamoufox_NotConfigured(t *testing.T) {
	p := New(Config{})
	_, err := p.fetchViaCamoufox(context.Background(), "https://x")
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("expected not-configured error, got %v", err)
	}
}

func TestFetchViaCamoufox_NotImplemented(t *testing.T) {
	p := New(Config{CamoufoxURL: "http://camoufox:3000"})
	_, err := p.fetchViaCamoufox(context.Background(), "https://x")
	if err == nil || !strings.Contains(err.Error(), "not yet implemented") {
		t.Fatalf("expected not-implemented error, got %v", err)
	}
}
