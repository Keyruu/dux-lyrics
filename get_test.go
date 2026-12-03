package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/duxlabs-dev/dux-go/lyrics"
)

func testServer(lookup getter, maxConcurrent int) http.Handler {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return newServer(lookup, maxConcurrent, logger).routes("")
}

func get(t *testing.T, handler http.Handler, params url.Values) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/get?"+params.Encode(), nil))
	return recorder
}

func decode(t *testing.T, recorder *httptest.ResponseRecorder) getResponse {
	t.Helper()
	var response getResponse
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return response
}

func params(extra map[string]string) url.Values {
	values := url.Values{"track_name": {"Song Title"}, "artist_name": {"The Artist"}}
	for key, value := range extra {
		values.Set(key, value)
	}
	return values
}

func TestGetReturnsSyncedLyricsWithCredit(t *testing.T) {
	var got lyrics.Request
	handler := testServer(func(_ context.Context, req lyrics.Request) (*lyrics.Result, error) {
		got = req
		return &lyrics.Result{
			Found:       true,
			Source:      lyrics.Unison,
			Attribution: lyrics.Attribution{Name: "Unison", Text: "Lyrics from Unison"},
			Lyrics: lyrics.Lyrics{
				Plain: "first\nsecond",
				Synced: []lyrics.Line{
					{Start: 0, Text: "first"},
					{Start: 65.5, Text: "zweite\nZeile"},
					{Start: 66, Text: "   "},
				},
			},
		}, nil
	}, 4)

	recorder := get(t, handler, params(map[string]string{"album_name": "The Album", "duration": "211"}))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	response := decode(t, recorder)
	if got.Title != "Song Title" || got.Artist != "The Artist" || got.Album != "The Album" {
		t.Fatalf("request metadata = %+v", got)
	}
	if got.Duration != 211*time.Second {
		t.Fatalf("duration = %v, want 211s", got.Duration)
	}
	if response.SyncedLyrics == nil {
		t.Fatalf("response = %+v, want synced lyrics", response)
	}
	want := "[00:00.00]first\n[01:05.50]zweite Zeile\n[01:05.50]Lyrics from Unison"
	if *response.SyncedLyrics != want {
		t.Fatalf("syncedLyrics = %q, want %q", *response.SyncedLyrics, want)
	}
	if response.PlainLyrics == nil || !strings.HasSuffix(*response.PlainLyrics, "Lyrics from Unison") {
		t.Fatalf("plainLyrics = %v, want the credit as the last line", response.PlainLyrics)
	}
	if response.AlbumName != "The Album" || response.Duration != 211 {
		t.Fatalf("response metadata = %+v", response)
	}
}

func TestGetPlainOnlyStillCarriesCredit(t *testing.T) {
	handler := testServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		return &lyrics.Result{
			Found:       true,
			Attribution: lyrics.Attribution{Name: "Better Lyrics"},
			Lyrics:      lyrics.Lyrics{Plain: "a\nb"},
		}, nil
	}, 1)

	response := decode(t, get(t, handler, params(nil)))
	if response.SyncedLyrics != nil {
		t.Fatalf("syncedLyrics = %v, want nil", *response.SyncedLyrics)
	}
	if response.PlainLyrics == nil || *response.PlainLyrics != "a\nb\nLyrics from Better Lyrics" {
		t.Fatalf("plainLyrics = %v", response.PlainLyrics)
	}
}

func TestGetWithoutDurationStillLooksUp(t *testing.T) {
	var got lyrics.Request
	handler := testServer(func(_ context.Context, req lyrics.Request) (*lyrics.Result, error) {
		got = req
		return &lyrics.Result{Found: true, Lyrics: lyrics.Lyrics{Plain: "a"}}, nil
	}, 1)

	if recorder := get(t, handler, params(nil)); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got.Duration != 0 {
		t.Fatalf("duration = %v, want unknown", got.Duration)
	}
}

func TestGetMissIsNotFound(t *testing.T) {
	handler := testServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		return &lyrics.Result{}, nil
	}, 1)
	if recorder := get(t, handler, params(nil)); recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", recorder.Code)
	}
}

func TestGetInstrumentalIsFound(t *testing.T) {
	handler := testServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		return &lyrics.Result{Found: true, Lyrics: lyrics.Lyrics{Instrumental: true}}, nil
	}, 1)
	recorder := get(t, handler, params(nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	response := decode(t, recorder)
	if !response.Instrumental || response.PlainLyrics != nil || response.SyncedLyrics != nil {
		t.Fatalf("response = %+v", response)
	}
}

func TestGetBadInput(t *testing.T) {
	called := false
	handler := testServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		called = true
		return &lyrics.Result{}, nil
	}, 1)

	cases := map[string]url.Values{
		"missing artist":  {"track_name": {"Song Title"}},
		"blank title":     {"track_name": {"  "}, "artist_name": {"The Artist"}},
		"zero duration":   params(map[string]string{"duration": "0"}),
		"bad duration":    params(map[string]string{"duration": "later"}),
		"absurd duration": params(map[string]string{"duration": "86401"}),
		"long title":      params(map[string]string{"track_name": strings.Repeat("x", 300)}),
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			if recorder := get(t, handler, values); recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", recorder.Code)
			}
		})
	}
	if called {
		t.Fatal("the lookup must not run for invalid input")
	}
}

func TestGetIgnoresBookkeepingQueryParameters(t *testing.T) {
	handler := testServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		return &lyrics.Result{Found: true, Lyrics: lyrics.Lyrics{Plain: "a"}}, nil
	}, 1)
	values := params(map[string]string{"id": "123", "isrc": "USRC17607839", "source": "any"})
	if recorder := get(t, handler, values); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
}

func TestGetRateLimitIsRetryable(t *testing.T) {
	handler := testServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		return nil, lyrics.ErrRateLimited
	}, 1)
	recorder := get(t, handler, params(nil))
	if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") == "" {
		t.Fatalf("status = %d, headers = %v", recorder.Code, recorder.Header())
	}
}

func TestGetUpstreamFailureIsRetryable(t *testing.T) {
	for name, lookupErr := range map[string]error{
		"deadline": context.DeadlineExceeded,
		"upstream": &lyrics.StatusError{Code: 502},
	} {
		t.Run(name, func(t *testing.T) {
			handler := testServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
				return nil, lookupErr
			}, 1)
			if recorder := get(t, handler, params(nil)); recorder.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", recorder.Code)
			}
		})
	}
}

func TestGetBoundsConcurrency(t *testing.T) {
	block := make(chan struct{})
	lookup := func(ctx context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		select {
		case <-block:
		case <-ctx.Done():
		}
		return &lyrics.Result{}, nil
	}
	handler := testServer(lookup, 1)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		get(t, handler, params(nil))
	}()
	time.Sleep(50 * time.Millisecond) // let the first lookup take the only slot

	recorder := get(t, handler, params(map[string]string{"track_name": "Other"}))
	close(block)
	wg.Wait()
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 for a saturated server", recorder.Code)
	}
}

func TestHealthz(t *testing.T) {
	recorder := httptest.NewRecorder()
	testServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		t.Fatal("health check must not look anything up")
		return nil, nil
	}, 1).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
}

func TestTokenIsRequiredWhenConfigured(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := newServer(func(_ context.Context, _ lyrics.Request) (*lyrics.Result, error) {
		return &lyrics.Result{}, nil
	}, 1, logger).routes("secret")

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/get?track_name=S&artist_name=A", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 without a token", recorder.Code)
	}

	request := httptest.NewRequest(http.MethodGet, "/get?track_name=S&artist_name=A", nil)
	request.Header.Set("Authorization", "Bearer secret")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for a miss with a valid token", recorder.Code)
	}
}

func TestParseProviders(t *testing.T) {
	providers, err := parseProviders(" betterlyrics , lrclib ,betterlyrics ")
	if err != nil {
		t.Fatalf("parseProviders: %v", err)
	}
	if len(providers) != 2 || providers[0] != lyrics.BetterLyrics || providers[1] != lyrics.LRCLIB {
		t.Fatalf("providers = %v", providers)
	}
	for _, value := range []string{"", " , ", "spotify", "betterlyrics,./evil"} {
		if _, err := parseProviders(value); err == nil {
			t.Fatalf("parseProviders(%q) must fail", value)
		}
	}
}

func TestAllDefaultProvidersAreKnown(t *testing.T) {
	for _, provider := range lyrics.DefaultProviders() {
		if !slicesContains(knownProviders, provider) {
			t.Fatalf("default provider %q is not allowed by the helper", provider)
		}
	}
}

func slicesContains(providers []lyrics.Provider, want lyrics.Provider) bool {
	for _, provider := range providers {
		if provider == want {
			return true
		}
	}
	return false
}

func TestIsWildcardAddress(t *testing.T) {
	wildcard := []string{"0.0.0.0:8787", "[::]:8787", ":8787", "0.0.0.0:0"}
	for _, addr := range wildcard {
		if !isWildcardAddress(addr) {
			t.Fatalf("%q must count as all interfaces", addr)
		}
	}
	loopback := []string{"127.0.0.1:8787", "[::1]:8787", "docker0:8787", "nonsense"}
	for _, addr := range loopback {
		if isWildcardAddress(addr) {
			t.Fatalf("%q must not count as all interfaces", addr)
		}
	}
}

func TestEnvironmentDefaults(t *testing.T) {
	t.Setenv("DUX_LYRICS_ADDR", "10.0.0.5:9999")
	t.Setenv("DUX_LYRICS_CACHE_DIR", "/tmp/dux-env-cache")
	t.Setenv("DUX_LYRICS_PROVIDERS", "lrclib,unison")
	t.Setenv("DUX_LYRICS_MAX_CONCURRENT", "3")
	t.Setenv("DUX_LYRICS_EMPTY", "  ")

	if got := envOr("DUX_LYRICS_ADDR", "127.0.0.1:8787"); got != "10.0.0.5:9999" {
		t.Fatalf("addr = %q", got)
	}
	if got := envOr("DUX_LYRICS_CACHE_DIR", "fallback"); got != "/tmp/dux-env-cache" {
		t.Fatalf("cache dir = %q", got)
	}
	if got := envOr("DUX_LYRICS_EMPTY", "fallback"); got != "fallback" {
		t.Fatalf("blank env must fall back, got %q", got)
	}
	if got := envIntOr("DUX_LYRICS_MAX_CONCURRENT", 8); got != 3 {
		t.Fatalf("max concurrent = %d", got)
	}
	if got := envIntOr("DUX_LYRICS_MAX_CONCURRENT_UNSET", 8); got != 8 {
		t.Fatalf("unset max concurrent = %d", got)
	}
}
