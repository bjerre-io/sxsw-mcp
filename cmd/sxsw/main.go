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
//	ENRICH_NETWORK                  (tcp4: reach MusicBrainz and Deezer over IPv4 only)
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
	bg := &enrich.Background{Pool: db, Cfg: enrich.Defaults(env("ENRICH_USER_AGENT", "sxsw/"+version), os.Getenv("ENRICH_NETWORK"), log)}
	if every > 0 {
		go bg.Schedule(ctx, every)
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
