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

	"github.com/bjerre-io/sxsw-mcp/internal/auth"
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

	mux, err := newMux(ctx, log, db, public, issuer, env("JWKS_URL", strings.TrimSuffix(issuer, "/")+"/oidc/certs"),
		list(env("READ_GROUPS", "sxsw")), list(env("WRITE_GROUPS", "sxsw-write")), nil)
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

// newMux: the health route, the protected-resource metadata, and the MCP endpoint
// behind the token check. keys is for tests (nil: Rauthy's JWKS at jwksURL).
func newMux(ctx context.Context, log *slog.Logger, db *pgxpool.Pool, public, issuer, jwksURL string,
	readGroups, writeGroups []string, keys jwt.Keyfunc) (*http.ServeMux, error) {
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

	t := &tools.Tools{DB: db, Log: log}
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
	return mux, nil
}
