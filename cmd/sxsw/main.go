// sxsw: the SXSW tracker as an MCP server (Streamable HTTP), behind the api-auth
// Worker and cloudflared on apps-1. Configuration from the environment:
//
//	LISTEN          127.0.0.1:8105
//	DATABASE_URL    postgres://sxsw@10.42.0.3/sxsw (password: PGPASSFILE or PGPASSWORD)
//	PUBLIC_URL      https://api.bjerre.io/mcp/sxsw (the resource, and the token audience)
//	ISSUER          https://auth.bjerre.io/auth/v1/
//	JWKS_URL        https://auth.bjerre.io/auth/v1/oidc/certs
//	READ_GROUPS     sxsw            (comma-separated)
//	WRITE_GROUPS    sxsw-write
//	API_PREFIX      /sxsw/api       (the JSON API for sxsw-web; unset: off)
//	API_AUDIENCE    sxsw-web        (the Rauthy client whose tokens the JSON API takes)
//	ENRICH_EVERY    168h            (MusicBrainz/Deezer enrichment in the background; 0: only on request)
//	ENRICH_USER_AGENT               (sent to MusicBrainz and Deezer; default sxsw/<version>)
//	ENRICH_NETWORK                  (tcp4: reach MusicBrainz, Deezer and YouTube over IPv4 only)
//	YOUTUBE_API_KEY                 (YouTube Data API v3; unset: no YouTube links)
//	YOUTUBE_EVERY   24h             (the YouTube step's schedule; it carries on where the quota stopped it)
//	YOUTUBE_DAILY_UNITS 9000        (stop for the day at this many quota units; Google gives 10,000)
//	YOUTUBE_SXSW_PLAYLISTS          (the festival's showcase playlists: 2027=PL…,2026=PL…)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/api"
	"github.com/bjerre-io/sxsw-mcp/internal/auth"
	"github.com/bjerre-io/sxsw-mcp/internal/enrich"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/bjerre-io/sxsw-mcp/internal/tools"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

var version = "dev"

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func list(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// playlists: "2027=PLa,PLb;2026=PLc" or "2027=PLa,2026=PLc".
func playlists(s string) (map[int][]string, error) {
	out := map[int][]string{}
	year := 0
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
		if y, id, ok := strings.Cut(part, "="); ok {
			n, err := strconv.Atoi(y)
			if err != nil {
				return nil, fmt.Errorf("YOUTUBE_SXSW_PLAYLISTS: %q is not a year", y)
			}
			year, part = n, id
		}
		if year == 0 || part == "" {
			return nil, fmt.Errorf("YOUTUBE_SXSW_PLAYLISTS: write year=playlist")
		}
		out[year] = append(out[year], part)
	}
	return out, nil
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	public := env("PUBLIC_URL", "https://api.bjerre.io/mcp/sxsw")
	issuer := env("ISSUER", "https://auth.bjerre.io/auth/v1/")

	db, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()

	every, err := time.ParseDuration(env("ENRICH_EVERY", "168h"))
	if err != nil {
		return fmt.Errorf("ENRICH_EVERY: %w", err)
	}
	ecfg := enrich.Defaults(env("ENRICH_USER_AGENT", "sxsw/"+version), os.Getenv("ENRICH_NETWORK"), log)
	ecfg.YouTubeKey = strings.TrimSpace(os.Getenv("YOUTUBE_API_KEY"))
	if ecfg.YouTubeDailyUnits, err = strconv.Atoi(env("YOUTUBE_DAILY_UNITS", "9000")); err != nil {
		return fmt.Errorf("YOUTUBE_DAILY_UNITS: %w", err)
	}
	if ecfg.SXSWPlaylists, err = playlists(os.Getenv("YOUTUBE_SXSW_PLAYLISTS")); err != nil {
		return err
	}
	ytEvery, err := time.ParseDuration(env("YOUTUBE_EVERY", "24h"))
	if err != nil {
		return fmt.Errorf("YOUTUBE_EVERY: %w", err)
	}
	bg := &enrich.Background{Pool: db, Cfg: ecfg}
	if every > 0 {
		go bg.Schedule(ctx, every, "artist-sources", enrich.Sources)
	}
	if ytEvery > 0 && ecfg.YouTubeKey != "" {
		go bg.Schedule(ctx, ytEvery, "youtube", enrich.YouTube)
	}

	mux, err := newMux(ctx, log, db, config{
		public: public, issuer: issuer, jwksURL: env("JWKS_URL", strings.TrimSuffix(issuer, "/")+"/oidc/certs"),
		readGroups: list(env("READ_GROUPS", "sxsw")), writeGroups: list(env("WRITE_GROUPS", "sxsw-write")),
		apiPrefix: os.Getenv("API_PREFIX"), apiAudience: env("API_AUDIENCE", "sxsw-web"),
		enrich: bg,
	}, nil)
	if err != nil {
		return err
	}

	srv := &http.Server{Addr: env("LISTEN", "127.0.0.1:8105"), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Info("listening", "addr", srv.Addr, "resource", public, "version", version)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type config struct {
	public, issuer, jwksURL string
	readGroups, writeGroups []string
	apiPrefix, apiAudience  string
	enrich                  *enrich.Background
}

// newMux: the health route, the protected-resource metadata, the MCP endpoint and the
// JSON API, each behind its token check. keys is for tests (nil: Rauthy's JWKS).
func newMux(ctx context.Context, log *slog.Logger, db *pgxpool.Pool, cfg config, keys jwt.Keyfunc) (*http.ServeMux, error) {
	public, issuer, jwksURL, readGroups, writeGroups := cfg.public, cfg.issuer, cfg.jwksURL, cfg.readGroups, cfg.writeGroups
	pu, err := url.Parse(public)
	if err != nil || pu.Path == "" {
		return nil, fmt.Errorf("PUBLIC_URL %q: need a URL with a path", public)
	}
	prefix := pu.Path // /mcp/sxsw
	metadataPath := "/.well-known/oauth-protected-resource" + prefix
	metadataURL := pu.Scheme + "://" + pu.Host + metadataPath

	verifier, err := auth.New(ctx, auth.Config{
		Issuer: issuer, JWKSURL: jwksURL, Audience: public,
		ReadGroups: readGroups, WriteGroups: writeGroups,
	}, keys)
	if err != nil {
		return nil, err
	}

	t := &tools.Tools{DB: db, Log: log, Enrich: cfg.enrich, Ctx: ctx}
	server := mcp.NewServer(&mcp.Implementation{Name: "sxsw", Title: "SXSW tracker", Version: version}, &mcp.ServerOptions{
		Instructions: "The SXSW tracker: artists, speakers, parties, films, venues for each festival year. " +
			"Start with search or list_parties; use schema then query for anything else.",
	})
	t.Register(server)
	t.RegisterWrite(server)
	go t.SyncPrompts(ctx, server, 5*time.Minute)

	mux := http.NewServeMux()
	mux.Handle(metadataPath, mcpauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               public,
		AuthorizationServers:   []string{issuer},
		ScopesSupported:        []string{"openid", "email", "groups"},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "SXSW tracker",
	}))
	mux.HandleFunc("GET "+prefix+"/health", func(w http.ResponseWriter, r *http.Request) {
		c, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(c); err != nil {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	// Requests come from cloudflared on 127.0.0.1 with Host api.bjerre.io, which the
	// SDK's DNS-rebinding guard would refuse; the fleet's loopback rule admits only
	// cloudflared to this port.
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true, Logger: log})
	mux.Handle(prefix, verifier.Middleware(metadataURL)(mcpHandler))

	// The JSON API takes tokens issued to the web client (aud sxsw-web), not MCP ones.
	if p := strings.TrimSuffix(cfg.apiPrefix, "/"); p != "" {
		if !strings.HasPrefix(p, "/") || p == prefix || strings.HasPrefix(p, prefix+"/") || strings.HasPrefix(prefix, p+"/") {
			return nil, fmt.Errorf("API_PREFIX %q: need a path of its own, apart from %s", cfg.apiPrefix, prefix)
		}
		if cfg.apiAudience == "" {
			return nil, errors.New("API_AUDIENCE is empty")
		}
		apiVerifier, err := auth.New(ctx, auth.Config{
			Issuer: issuer, JWKSURL: jwksURL, Audience: cfg.apiAudience,
			ReadGroups: readGroups, WriteGroups: writeGroups,
		}, keys)
		if err != nil {
			return nil, err
		}
		a := &api.API{DB: db, Log: log}
		mux.Handle(p+"/", apiVerifier.JSONMiddleware(http.StripPrefix(p, a.Handler())))
	}
	return mux, nil
}
