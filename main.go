// Command dux_lyrics_helper serves dux-go lyrics lookups as an LRCLIB-compatible
// API, so Music Assistant (or any other LRCLIB client) can use it by pointing
// its lyrics API URL at this process.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/duxlabs-dev/dux-go/lyrics"
)

const (
	// Identifies this installation to the lyrics providers.
	userAgent = "dux-lyrics (+https://github.com/duxlabs-dev/dux-go)"
)

// knownProviders is the only set of provider ids a caller may enable.
var knownProviders = []lyrics.Provider{
	lyrics.BetterLyrics,
	lyrics.Unison,
	lyrics.LyricsPlus,
	lyrics.KuGou,
	lyrics.LRCLIB,
	lyrics.YouTubeMusic,
}

func main() {
	// Every setting can come from the environment, which is how a container is
	// configured; a flag still wins over the environment for one-off runs.
	addr := flag.String("addr", envOr("DUX_LYRICS_ADDR", "127.0.0.1:8787"), "listen address (env DUX_LYRICS_ADDR); keep it on loopback unless the helper sits on a private network")
	cacheDir := flag.String("cache-dir", envOr("DUX_LYRICS_CACHE_DIR", defaultCacheDir()), "persistent dux lyrics cache directory (env DUX_LYRICS_CACHE_DIR)")
	providers := flag.String("providers", envOr("DUX_LYRICS_PROVIDERS", providerList(lyrics.DefaultProviders())), "enabled provider ids, comma separated, in priority order (env DUX_LYRICS_PROVIDERS)")
	token := flag.String("token", os.Getenv("DUX_LYRICS_TOKEN"), "require this bearer token (env DUX_LYRICS_TOKEN); needed when other hosts can reach the helper")
	maxConcurrent := flag.Int("max-concurrent", envIntOr("DUX_LYRICS_MAX_CONCURRENT", 8), "maximum concurrent lookups (env DUX_LYRICS_MAX_CONCURRENT)")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	enabled, err := parseProviders(*providers)
	if err != nil {
		logger.Error("invalid -providers", "error", err)
		os.Exit(2)
	}
	if err := os.MkdirAll(*cacheDir, 0o700); err != nil {
		logger.Error("cannot create cache dir", "dir", *cacheDir, "error", err)
		os.Exit(1)
	}

	client := lyrics.New(lyrics.Options{CacheDir: *cacheDir, UserAgent: userAgent})
	client.Prune()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go pruneDaily(ctx, client, logger)

	srv := newServer(func(ctx context.Context, req lyrics.Request) (*lyrics.Result, error) {
		req.Providers = enabled
		return client.Lookup(ctx, req)
	}, *maxConcurrent, logger)

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           srv.routes(*token),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      lookupTimeout + 5*time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	if isWildcardAddress(*addr) && *token == "" {
		logger.Warn(
			"listening on all interfaces without -token: anyone who can reach this port can query lyrics",
			"addr", *addr,
		)
	}
	logger.Info("listening", "addr", *addr, "cache_dir", *cacheDir, "providers", providerList(enabled), "auth", *token != "")
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server failed", "error", err)
		os.Exit(1)
	}
}

// envOr returns the environment value for key, or fallback when it is unset or blank.
func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

// envIntOr is envOr for integers; an unparsable value falls back to the default.
func envIntOr(key string, fallback int) int {
	if value, err := strconv.Atoi(envOr(key, "")); err == nil {
		return value
	}
	return fallback
}

// isWildcardAddress reports whether the listen address accepts connections from
// every interface, which is only safe on a private network or with a token.
func isWildcardAddress(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return host == "" || host == "0.0.0.0" || host == "::"
}

func pruneDaily(ctx context.Context, client *lyrics.Client, logger *slog.Logger) {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			client.Prune()
			logger.Debug("pruned lyrics cache")
		}
	}
}

func parseProviders(value string) ([]lyrics.Provider, error) {
	var providers []lyrics.Provider
	for _, name := range strings.Split(value, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		provider := lyrics.Provider(name)
		if !slices.Contains(knownProviders, provider) {
			return nil, errors.New("unknown provider " + name)
		}
		if !slices.Contains(providers, provider) {
			providers = append(providers, provider)
		}
	}
	if len(providers) == 0 {
		return nil, errors.New("at least one provider is required")
	}
	return providers, nil
}

func providerList(providers []lyrics.Provider) string {
	names := make([]string, len(providers))
	for i, provider := range providers {
		names[i] = string(provider)
	}
	return strings.Join(names, ",")
}

func defaultCacheDir() string {
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "dux-lyrics")
}
