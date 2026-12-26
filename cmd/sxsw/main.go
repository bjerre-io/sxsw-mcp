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
//	TOGETHER_GROUPS sxsw-together   (may listen together and play on a TV)
//	API_PREFIX      /sxsw/api       (the JSON API for sxsw-web; unset: off)
//	API_AUDIENCE    sxsw-web        (the Rauthy client whose tokens the JSON API takes)
//	ENRICH_EVERY    168h            (MusicBrainz/Deezer enrichment in the background; 0: only on request)
//	ENRICH_USER_AGENT               (sent to MusicBrainz and Deezer; default sxsw/<version>)
//	ENRICH_NETWORK                  (tcp4: reach MusicBrainz, Deezer and YouTube over IPv4 only)
//	YOUTUBE_API_KEY                 (YouTube Data API v3; unset: no YouTube links)
//	RAUTHY_API_KEY                  (Users: read; unset: any address can be invited)
//	YOUTUBE_EVERY   24h             (the YouTube step's schedule; it carries on where the quota stopped it)
//	YOUTUBE_DAILY_UNITS 9000        (stop for the day at this many quota units; Google gives 10,000)
//	YOUTUBE_SXSW_PLAYLISTS          (the festival's showcase playlists: 2027=PL…,2026=PL…)
//	SOUND_EVERY                     (ask the sxsw-sound worker for a run this often, e.g. 168h; unset: only on request)
//	SOUND_SOCKET                    (a Unix socket serving only /v1/sound/*, no token, e.g. /run/sxsw/sound.sock; unset: off)
//	SOUND_SOCKET_UIDS               (comma-separated uids allowed on the socket, by SO_PEERCRED; unset: whoever the file mode lets in)
//	SOUND_SOCKET_GROUP              (group name or gid to give the socket file, mode 0660; unset: the process's group)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/accounts"
	"github.com/bjerre-io/sxsw-mcp/internal/api"
	"github.com/bjerre-io/sxsw-mcp/internal/auth"
	"github.com/bjerre-io/sxsw-mcp/internal/enrich"
	"github.com/bjerre-io/sxsw-mcp/internal/lounge"
	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/bjerre-io/sxsw-mcp/internal/research"
	"github.com/bjerre-io/sxsw-mcp/internal/sound"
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
	var read *pgxpool.Pool
	if dsn := os.Getenv("READ_DATABASE_URL"); dsn != "" {
		if read, err = store.OpenRead(ctx, dsn, os.Getenv("READ_DATABASE_PASSWORD")); err != nil {
			return err
		}
		defer read.Close()
	} else {
		log.Warn("READ_DATABASE_URL is not set: the query tool is off")
	}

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

	snd := &sound.Service{DB: db, Log: log, Ctx: ctx}
	if v := os.Getenv("SOUND_EVERY"); v != "" && v != "0" {
		soundEvery, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("SOUND_EVERY: %w", err)
		}
		if soundEvery > 0 {
			go snd.Schedule(ctx, soundEvery)
		}
	}
	if path := os.Getenv("SOUND_SOCKET"); path != "" {
		sock, err := soundSocket(snd, path, os.Getenv("SOUND_SOCKET_UIDS"), os.Getenv("SOUND_SOCKET_GROUP"), log)
		if err != nil {
			return err
		}
		defer func() {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			sock.Close(sctx)
		}()
		log.Info("sound socket", "path", path)
	}

	// The rules for pages about an act may have changed with this release.
	go func() {
		switch n, err := research.Rejudge(ctx, db); {
		case err != nil:
			log.Error("research: judging the pages again", "err", err)
		case n > 0:
			log.Info("research: pages judged again", "changed", n)
		}
	}()

	go forgetAddresses(ctx, db, log)

	tvHTTP := &http.Client{Transport: ecfg.HTTP.Transport} // as the lookups, without their timeout
	tv := lounge.New(ctx, tvHTTP, log)

	var who *accounts.Service
	if key := os.Getenv("RAUTHY_API_KEY"); key != "" {
		who = &accounts.Service{Issuer: issuer, Key: key, HTTP: &http.Client{},
			Groups: append(list(env("READ_GROUPS", "sxsw")), list(env("WRITE_GROUPS", "sxsw-write"))...)}
	}

	mux, err := newMux(ctx, log, db, config{
		public: public, issuer: issuer, jwksURL: env("JWKS_URL", strings.TrimSuffix(issuer, "/")+"/oidc/certs"),
		readGroups: list(env("READ_GROUPS", "sxsw")), writeGroups: list(env("WRITE_GROUPS", "sxsw-write")),
		togetherGroups: list(env("TOGETHER_GROUPS", "sxsw-together")),
		apiPrefix:      os.Getenv("API_PREFIX"), apiAudience: env("API_AUDIENCE", "sxsw-web"),
		enrich: bg, sound: snd, tv: tv, read: read, accounts: who,
	}, nil)
	if err != nil {
		return err
	}

	srv := &http.Server{Addr: env("LISTEN", "127.0.0.1:8105"), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	log.Info("listening", "addr", srv.Addr, "resource", public, "version", version)
	return serve(ctx, srv, ln, 10*time.Second)
}

// forgetAddresses deletes, now and every hour, the addresses of invites that are over.
func forgetAddresses(ctx context.Context, db *pgxpool.Pool, log *slog.Logger) {
	for {
		if _, err := mine.ForgetAddresses(ctx, db); err != nil && ctx.Err() == nil {
			log.Error("invites: deleting those that are over", "err", err)
		}
		select {
		case <-time.After(time.Hour):
		case <-ctx.Done():
			return
		}
	}
}

// serve answers requests until ctx ends, then lets those under way finish, for grace at most.
func serve(ctx context.Context, srv *http.Server, ln net.Listener, grace time.Duration) error {
	stopped := make(chan error, 1)
	failed := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-failed:
			return
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
		defer cancel()
		stopped <- srv.Shutdown(sctx)
	}()
	// Serve returns as soon as Shutdown begins, not when it is done.
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		close(failed)
		return err
	}
	if err := <-stopped; err != nil {
		return fmt.Errorf("requests cut off at shutdown: %w", err)
	}
	return nil
}

// endListens answers the open subscriptions/listen requests when ctx ends. A client keeps
// one open for as long as it is there, so serve would wait for it in vain; other requests
// are left to finish.
func endListens(ctx context.Context) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(rctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "subscriptions/listen" {
				var cancel context.CancelFunc
				rctx, cancel = context.WithCancel(rctx)
				defer cancel()
				defer context.AfterFunc(ctx, cancel)()
			}
			return next(rctx, method, req)
		}
	}
}

type config struct {
	public, issuer, jwksURL string
	readGroups, writeGroups []string
	togetherGroups          []string
	apiPrefix, apiAudience  string
	enrich                  *enrich.Background
	sound                   *sound.Service
	tv                      *lounge.Service
	read                    *pgxpool.Pool     // the query tool's login
	accounts                *accounts.Service // nil without a key for Rauthy
}

// soundSocket starts the sound routes on a Unix socket (SOUND_SOCKET), with the uids
// allowed (SOUND_SOCKET_UIDS) and the file's group (SOUND_SOCKET_GROUP).
func soundSocket(snd *sound.Service, path, uidList, group string, log *slog.Logger) (*sound.Socket, error) {
	var uids []uint32
	for _, u := range list(uidList) {
		n, err := strconv.ParseUint(u, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("SOUND_SOCKET_UIDS: %q is not a uid", u)
		}
		uids = append(uids, uint32(n))
	}
	gid := -1
	if group != "" {
		if n, err := strconv.Atoi(group); err == nil {
			gid = n
		} else if g, err := user.LookupGroup(group); err == nil {
			gid, _ = strconv.Atoi(g.Gid)
		} else {
			return nil, fmt.Errorf("SOUND_SOCKET_GROUP: %w", err)
		}
	}
	return sound.ListenSocket(path, uids, gid, snd.Handler(), log)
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

	t := &tools.Tools{DB: db, Read: cfg.read, Log: log, Enrich: cfg.enrich, Ctx: ctx, Sound: cfg.sound}
	server := mcp.NewServer(&mcp.Implementation{Name: "sxsw", Title: "SXSW tracker", Version: version}, &mcp.ServerOptions{
		Instructions: "The SXSW tracker: artists, speakers, parties, films, venues for each festival year. " +
			"Start with search or list_parties; use schema then query for anything else.",
	})
	server.AddReceivingMiddleware(endListens(ctx))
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
			ReadGroups: readGroups, WriteGroups: writeGroups, TogetherGroups: cfg.togetherGroups,
		}, keys)
		if err != nil {
			return nil, err
		}
		a := &api.API{DB: db, Log: log, TV: cfg.tv, Accounts: cfg.accounts}
		mux.Handle(p+"/", apiVerifier.JSONMiddleware(http.StripPrefix(p, a.Handler())))
		// The sxsw-sound worker's routes, for running it off apps-1 (on apps-1 it uses
		// SOUND_SOCKET): the write group, todo included.
		if cfg.sound != nil {
			mux.Handle(p+"/v1/sound/", apiVerifier.JSONMiddleware(sound.RequireWrite(http.StripPrefix(p, cfg.sound.Handler()))))
		}
	}
	return mux, nil
}
