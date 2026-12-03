# dux-lyrics

A small self-hosted **lyrics API that speaks the [LRCLIB](https://lrclib.net) contract**,
backed by [`dux-go/lyrics`](https://github.com/duxlabs-dev/dux-go): one long-lived
process that combines BetterLyrics, Unison, LyricsPlus, KuGou, LRCLIB and YouTube
Music behind one endpoint, with caching, request deduplication and provider rate
limits from the library.

Point any LRCLIB client at it — for Music Assistant that is the LRCLIB metadata
provider's API URL — and tracks that a single source misses get looked up in six.

```text
client ── GET /get ──► dux-lyrics ──► BetterLyrics · Unison · LyricsPlus
                                      KuGou · LRCLIB · YouTube Music
                         │
                         └── persistent cache, singleflight, rate limits
```

Unofficial. Not affiliated with LRCLIB, the dux-go authors or any listed source.
MIT-licensed engine, lyrics are not: see [Limits](#limits).

## API

| Route | |
| --- | --- |
| `GET /get` | LRCLIB-compatible lookup |
| `GET /healthz` | liveness, `{"status":"ok"}` |

Query parameters:

| Parameter | |
| --- | --- |
| `track_name`, `artist_name` | required |
| `album_name`, `duration` (seconds) | optional, improve matching |
| anything else | ignored, so existing LRCLIB clients keep working |

| Response | Meaning |
| --- | --- |
| `200` `{trackName, artistName, albumName, duration, instrumental, plainLyrics, syncedLyrics}` | lyrics found, at least one of `syncedLyrics`/`plainLyrics` set, or `instrumental` |
| `404` | no source has lyrics for this track — a definite miss |
| `400` | unusable metadata |
| `429` | concurrency cap or upstream rate limit — retryable |
| `503` | upstream failure or timeout — retryable, never cached as a miss |

`syncedLyrics` is ordinary line-synchronized LRC (`[mm:ss.xx]text`). dux-go's word
timing is dropped on purpose: the contract and most clients are line based.

### Attribution

The LRCLIB contract has no field for the source credit, so the helper appends it as
the **last lyric line**, sharing the last line's timestamp:

```lrc
[03:37.24]Denk' an dich und lass' ihn fliegen
[03:37.24]Lyrics from Unison
```

Unison requires that wording; other sources fall back to `Lyrics from <name>`. A
renderer will highlight and scroll it like a lyric — that is the trade for
attribution without a schema change. Do not remove it if you redistribute results.

## Run

```sh
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go build -mod=vendor -o dux-lyrics .
./dux-lyrics -addr 127.0.0.1:8787 -cache-dir ~/.cache/dux-lyrics

curl -s localhost:8787/healthz
curl -s 'localhost:8787/get?track_name=99%20Luftballons&artist_name=Nena&duration=229'
```

Every setting has an environment variable and a flag; **a flag wins over the
environment**, which is what containers need and one-off runs find convenient.

| Flag | Environment | Default | |
| --- | --- | --- | --- |
| `-addr` | `DUX_LYRICS_ADDR` | `127.0.0.1:8787` | listen address; keep loopback unless it sits on a private network |
| `-cache-dir` | `DUX_LYRICS_CACHE_DIR` | `~/.cache/dux-lyrics` | lyrics cache, the only writable path it needs |
| `-providers` | `DUX_LYRICS_PROVIDERS` | all six, in dux order | comma-separated allowlist, validated at startup |
| `-max-concurrent` | `DUX_LYRICS_MAX_CONCURRENT` | `8` | concurrent lookups; beyond it the caller gets `429` |
| `-token` | `DUX_LYRICS_TOKEN` | empty | require `Authorization: Bearer <token>`; needed only when other hosts can reach it |

## Nix

`flake.nix` provides the package, the container image and the checks. Dependencies are
vendored, so neither the Go build nor the image needs a module proxy.

```sh
nix build .#default            # ./result/bin/dux-lyrics
nix run .                      # loopback:8787, cache in the user cache dir
nix build .#docker             # result is a docker-archive
docker load < result           # → dux-lyrics:local
docker run --rm -p 127.0.0.1:8787:8787 -v dux-lyrics-cache:/data dux-lyrics:local

nix develop                    # go, gopls, gotools
nix flake check                # builds the package with its tests
nix fmt
```

The image sets the entrypoint to `dux-lyrics` and configures itself through
environment, so no arguments are needed: `DUX_LYRICS_ADDR=127.0.0.1:8787` and
`DUX_LYRICS_CACHE_DIR=/data`. It runs as `nobody`, ships CA certificates and writes
only `/data`.

Loopback is deliberate: with `network_mode: host` a container binds the *host's*
interfaces, so `0.0.0.0` would mean "every interface on this machine". Bridge users
switch the bind address and publish on the host's loopback:

```sh
docker run --rm -p 127.0.0.1:8787:8787 -v dux-lyrics-cache:/data \
  -e DUX_LYRICS_ADDR=0.0.0.0:8787 dux-lyrics:local
```

Binding all interfaces without `DUX_LYRICS_TOKEN` also logs a warning at startup —
anyone who can reach the port can then query lyrics.

The `dux-go` module pin lives in `go.mod` and is vendored under `vendor/`; bump it with
`go get github.com/duxlabs-dev/dux-go@<version> && go mod vendor`.

## Behaviour worth knowing

* **One client, one cache.** A single `lyrics.Client` per process gives the caching,
  `singleflight` dedup and per-provider token buckets (burst 10, 1 per 2 s). A shared
  `-cache-dir` survives restarts; positives stay until pruned (90 days), misses for
  14 days.
* **No untrusted inputs.** The API takes metadata only: no provider URLs, no commands,
  no local file paths, so a caller cannot steer the helper at an arbitrary endpoint.
  Providers are fixed at startup.
* **Miss vs outage.** A definite miss is `404` and may be cached by clients; an
  upstream failure or timeout is `503` and must never be cached as "no lyrics".
* **Bounded.** Body/field sizes, `duration`, concurrency and a 20 s lookup ceiling
  (dux itself gives up after 12 s) are all capped.

## Limits

* Line-synchronized lyrics only; word timing from BetterLyrics/Unison/LyricsPlus/KuGou
  is discarded.
* Matching is metadata-based (title/artist/album/duration ±8 s), so live, remastered or
  edited cuts can still get the wrong timeline.
* The sources are third-party, unauthenticated services whose availability, formats and
  terms can change. Keep the attribution, do not redistribute lyrics, and treat this as
  a private installation — the MIT license covers this code, not the lyrics.
* Linux is the baseline: dux-go's command-provider code is Unix specific, so native
  Windows builds are untested.
