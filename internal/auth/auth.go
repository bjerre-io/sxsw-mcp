// Package auth checks Rauthy access tokens again behind the api-auth Worker, with the
// same rules (app_deploy docs/api-design.md): signature against Rauthy's JWKS, issuer,
// expiry (60 s leeway), typ Bearer, the expected aud (the MCP URL per RFC 8707, or the
// web client id for the JSON API), and the groups. Fails closed: a token that doesn't pass every check gets nothing.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
)

const Leeway = 60 * time.Second

// Keys in TokenInfo.Extra.
const (
	CanWriteKey = "can_write"
	EmailKey    = "email"
)

type Config struct {
	Issuer      string   // https://auth.bjerre.io/auth/v1/
	JWKSURL     string   // https://auth.bjerre.io/auth/v1/oidc/certs
	Audience    string   // https://api.bjerre.io/mcp/sxsw (MCP) or sxsw-web (JSON API)
	ReadGroups  []string // any of these: read tools
	WriteGroups []string // any of these: write tools as well
	// TogetherGroups: any of these: listening together and playing on a TV, beside reading.
	TogetherGroups []string
}

type Claims struct {
	jwt.RegisteredClaims
	Typ   string `json:"typ"`
	Azp   string `json:"azp"`
	Email string `json:"email"`
	// Checked: Rauthy knows that the address is theirs.
	Checked bool     `json:"email_verified"`
	Groups  []string `json:"groups"`
}

// Who is in the request context once the token passed.
type Who struct {
	Subject string
	Email   string
	// Address is Email in lower case if Rauthy has checked that it is theirs, else empty.
	Address  string
	Client   string
	CanRead  bool
	CanWrite bool
	// CanListen: together with the crew, and on a TV.
	CanListen bool
}

type whoKey struct{}

func FromContext(ctx context.Context) *Who {
	w, _ := ctx.Value(whoKey{}).(*Who)
	return w
}

type Verifier struct {
	cfg  Config
	keys jwt.Keyfunc
}

// New fetches Rauthy's keys in the background and refreshes them (on an unknown kid
// too, rate-limited). keys is for tests; nil means the remote JWKS.
func New(ctx context.Context, cfg Config, keys jwt.Keyfunc) (*Verifier, error) {
	if keys == nil {
		kf, err := keyfunc.NewDefaultCtx(ctx, []string{cfg.JWKSURL})
		if err != nil {
			return nil, fmt.Errorf("JWKS: %w", err)
		}
		keys = kf.Keyfunc
	}
	return &Verifier{cfg: cfg, keys: keys}, nil
}

// Parse returns the token's claims if it passes every check but the group.
func (v *Verifier) Parse(token string) (*Claims, error) {
	var c Claims
	_, err := jwt.ParseWithClaims(token, &c, v.keys,
		jwt.WithIssuer(v.cfg.Issuer),
		jwt.WithAudience(v.cfg.Audience),
		jwt.WithLeeway(Leeway),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithValidMethods([]string{"RS256", "RS384", "RS512", "ES256", "ES384", "EdDSA"}),
	)
	if err != nil {
		return nil, err
	}
	if c.Typ != "Bearer" {
		return nil, errors.New("not an access token")
	}
	if c.Subject == "" {
		// Client-credentials tokens have no user; this server serves people only.
		return nil, errors.New("not a user token")
	}
	return &c, nil
}

func anyOf(have, want []string) bool {
	return slices.ContainsFunc(have, func(g string) bool { return slices.Contains(want, g) })
}

// who the token is for, and what their groups let them do.
func (v *Verifier) who(c *Claims) *Who {
	write := anyOf(c.Groups, v.cfg.WriteGroups)
	address := ""
	if c.Checked {
		address = strings.ToLower(c.Email)
	}
	return &Who{Subject: c.Subject, Email: c.Email, Address: address, Client: c.Azp, CanRead: write || anyOf(c.Groups, v.cfg.ReadGroups), CanWrite: write,
		CanListen: anyOf(c.Groups, v.cfg.TogetherGroups)}
}

// Middleware: 401 with resource_metadata (the SDK's) for a missing or invalid token,
// 403 for a valid token outside the read groups.
func (v *Verifier) Middleware(resourceMetadataURL string) func(http.Handler) http.Handler {
	verify := func(ctx context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		c, err := v.Parse(token)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", mcpauth.ErrInvalidToken, err)
		}
		return &mcpauth.TokenInfo{
			UserID:     c.Subject,
			Expiration: c.ExpiresAt.Time,
			Extra:      map[string]any{"claims": c},
		}, nil
	}
	bearer := mcpauth.RequireBearerToken(verify, &mcpauth.RequireBearerTokenOptions{
		ResourceMetadataURL: resourceMetadataURL,
		ClockSkew:           Leeway,
	})
	return func(next http.Handler) http.Handler {
		return bearer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := mcpauth.TokenInfoFromContext(r.Context()).Extra["claims"].(*Claims)
			who := v.who(c)
			if !who.CanRead {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error="insufficient_scope", resource_metadata=%q`, resourceMetadataURL))
				http.Error(w, "not allowed", http.StatusForbidden)
				return
			}
			// Tools see the token as req.Extra.TokenInfo; the write tools check this.
			ti := mcpauth.TokenInfoFromContext(r.Context())
			ti.Extra[CanWriteKey] = who.CanWrite
			ti.Extra[EmailKey] = who.Email
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), whoKey{}, who)))
		}))
	}
}

// JSONMiddleware is for the plain JSON API (no MCP discovery): 401 with a bare Bearer
// challenge for a missing or invalid token, 403 outside the read groups. Handlers get
// the caller from FromContext.
func (v *Verifier) JSONMiddleware(next http.Handler) http.Handler {
	fail := func(w http.ResponseWriter, status int, code, desc string) {
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error=%q`, code))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, "{\"error\":%q,\"error_description\":%q}\n", code, desc)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || tok == "" {
			fail(w, http.StatusUnauthorized, "invalid_request", "missing bearer token")
			return
		}
		c, err := v.Parse(tok)
		if err != nil {
			fail(w, http.StatusUnauthorized, "invalid_token", "token rejected")
			return
		}
		who := v.who(c)
		if !who.CanRead {
			fail(w, http.StatusForbidden, "insufficient_scope", "not allowed")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), whoKey{}, who)))
	})
}
