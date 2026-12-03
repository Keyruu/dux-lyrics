package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/duxlabs-dev/dux-go/lyrics"
)

const (
	// The bookkeeping fields LRCLIB clients send are tiny; anything larger is not a track.
	maxFieldChars = 256
	// dux gives up after 12s; the extra time covers a slow client of ours, not a second attempt.
	lookupTimeout = 20 * time.Second
	// A track longer than a day is never a track, so anything above it is bad input.
	maxDurationSeconds = 24 * 60 * 60
)

// getResponse is the subset of the LRCLIB /get contract Music Assistant reads.
// Field names must stay exactly these: the provider looks up syncedLyrics and
// then plainLyrics.
type getResponse struct {
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	AlbumName    string  `json:"albumName"`
	Duration     float64 `json:"duration"`
	Instrumental bool    `json:"instrumental"`
	PlainLyrics  *string `json:"plainLyrics"`
	SyncedLyrics *string `json:"syncedLyrics"`
}

type errorResponse struct {
	Error string `json:"error"`
}

// getter matches (lyrics.Client).Lookup and is the seam the tests fake.
type getter func(ctx context.Context, req lyrics.Request) (*lyrics.Result, error)

type server struct {
	lookup getter
	sem    chan struct{}
	logger *slog.Logger
}

func newServer(lookup getter, maxConcurrent int, logger *slog.Logger) *server {
	return &server{
		lookup: lookup,
		sem:    make(chan struct{}, max(1, maxConcurrent)),
		logger: logger,
	}
}

func (s *server) routes(token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /get", func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			writeJSON(w, http.StatusUnauthorized, errorResponse{Error: "unauthorized"})
			return
		}
		s.handleGet(w, r)
	})
	return mux
}

func (s *server) handleGet(w http.ResponseWriter, r *http.Request) {
	req, duration, err := parseGetRequest(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}

	// Saturation is reported as retryable: a caller must not cache it as a miss.
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: "too many concurrent lookups"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()

	s.logger.Debug("lookup", "title", req.Title, "artist", req.Artist)
	result, err := s.lookup(ctx, req)
	if err != nil {
		if r.Context().Err() != nil {
			return // the caller is gone; nothing to report
		}
		switch {
		case errors.Is(err, lyrics.ErrRateLimited):
			w.Header().Set("Retry-After", "30")
			writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: "rate limited by an upstream lyrics provider"})
		case errors.Is(err, context.DeadlineExceeded):
			writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "lyrics lookup timed out"})
		default:
			s.logger.Warn("lookup failed", "title", req.Title, "artist", req.Artist, "error", err)
			writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "upstream lyrics lookup failed"})
		}
		return
	}

	response, found := toGetResponse(result)
	if !found {
		// 404 is LRCLIB's definite miss, so a client caches "no lyrics" instead of
		// retrying, and never treats an outage as one.
		writeJSON(w, http.StatusNotFound, errorResponse{Error: "no lyrics found"})
		return
	}
	// Echo the requested metadata the way LRCLIB does, so clients can log/match it.
	response.TrackName = req.Title
	response.ArtistName = req.Artist
	response.AlbumName = req.Album
	response.Duration = float64(duration) / float64(time.Second)
	writeJSON(w, http.StatusOK, response)
}

func parseGetRequest(r *http.Request) (lyrics.Request, time.Duration, error) {
	query := r.URL.Query()
	title := strings.TrimSpace(query.Get("track_name"))
	artist := strings.TrimSpace(query.Get("artist_name"))
	album := strings.TrimSpace(query.Get("album_name"))
	if title == "" || artist == "" {
		return lyrics.Request{}, 0, errors.New("track_name and artist_name are required")
	}
	if len(title) > maxFieldChars || len(artist) > maxFieldChars || len(album) > maxFieldChars {
		return lyrics.Request{}, 0, errors.New("track_name, artist_name or album_name is too long")
	}
	req := lyrics.Request{Title: title, Artist: artist, Album: album}
	var duration time.Duration
	if value := strings.TrimSpace(query.Get("duration")); value != "" {
		seconds, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) ||
			seconds <= 0 || seconds > maxDurationSeconds {
			return lyrics.Request{}, 0, errors.New("duration must be a positive number of seconds")
		}
		duration = time.Duration(seconds * float64(time.Second))
		req.Duration = duration
	}
	return req, duration, nil
}

// toGetResponse maps a dux result onto the LRCLIB fields, with the source credit
// appended as the last lyric so attribution survives a contract that has no
// field for it. found is false when there is nothing to show at all.
func toGetResponse(result *lyrics.Result) (getResponse, bool) {
	if result == nil || !result.Found || result.Empty() {
		return getResponse{}, false
	}
	credit := creditText(result.Attribution)
	response := getResponse{Instrumental: result.Instrumental}

	if synced := toLRC(result.Synced, credit); synced != "" {
		response.SyncedLyrics = &synced
	}
	plain := strings.TrimSpace(result.Plain)
	if credit != "" {
		plain = strings.TrimSpace(plain + "\n" + credit)
	}
	if plain != "" {
		response.PlainLyrics = &plain
	}
	return response, response.SyncedLyrics != nil || response.PlainLyrics != nil || response.Instrumental
}

// creditText is the wording the source asks for, falling back to its name.
func creditText(attribution lyrics.Attribution) string {
	if text := strings.TrimSpace(attribution.Text); text != "" {
		return text
	}
	if name := strings.TrimSpace(attribution.Name); name != "" {
		return "Lyrics from " + name
	}
	return ""
}

// toLRC renders dux's timed lines as ordinary line-synchronized LRC. Word timing
// is dropped: Music Assistant's lyric model and renderer are line based.
func toLRC(lines []lyrics.Line, credit string) string {
	rendered := make([]string, 0, len(lines)+1)
	lastStart := 0.0
	for _, line := range lines {
		text := sanitize(line.Text)
		if text == "" {
			continue
		}
		start := math.Max(0, float64(line.Start))
		lastStart = start
		rendered = append(rendered, lrcTimestamp(start)+text)
	}
	// Same timestamp as the last line: the credit shows up as the final line
	// without inventing a moment in the song that never happens.
	if credit != "" && len(rendered) > 0 {
		rendered = append(rendered, lrcTimestamp(lastStart)+credit)
	}
	return strings.Join(rendered, "\n")
}

func lrcTimestamp(seconds float64) string {
	minutes := int(seconds) / 60
	rest := seconds - float64(minutes*60)
	return fmt.Sprintf("[%02d:%05.2f]", minutes, rest)
}

// sanitize keeps one line one line: embedded breaks would corrupt the LRC.
func sanitize(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
