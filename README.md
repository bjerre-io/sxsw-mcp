# sxsw-mcp

The SXSW tracker (artists, speakers, parties, films, venues) on PostgreSQL, served
as an MCP server over Streamable HTTP. Runs on a NixOS fleet behind a Cloudflare
Worker and tunnel; people sign in with an OAuth server (Rauthy) and the tokens are
checked again here.

- `cmd/sxsw`: the server. Configuration from the environment (see the top of
  `cmd/sxsw/main.go`); applies the schema (`internal/store/migrations`) at start.
- `cmd/sxsw-import`: one-time copy of the old SQLite/D1 database into an empty schema.
  Stops on any value that doesn't convert; prints counts and key hashes from both sides.

## Tools
Read: `schema`, `search` (full text + fuzzy names), `list`, `list_parties` (day plan
with overlaps), `query` (one read-only SELECT, 5 s, 500 rows, under a SELECT-only role).
Write (group `sxsw-write`): `upsert_artist`, `upsert_speaker`, `upsert_party`,
`upsert_film`, `upsert_venue`, `upsert_ai_resource`, `log_refresh`. No deletes.
The `prompts` table is served as MCP prompts.

## Auth
A request needs a bearer access token from the configured issuer, signed with a key
from its JWKS, with this server's URL in `aud` (RFC 8707), `typ` = `Bearer`, a user
(`sub`), and a group from `READ_GROUPS`. Unauthenticated requests get 401 with
`resource_metadata` (RFC 9728), served at
`/.well-known/oauth-protected-resource/<path>`.

## Database
Role `sxsw` owns database `sxsw` and must be a member of `sxsw_read` (NOLOGIN), which
the `query` tool switches to. Both are created by whoever runs PostgreSQL.

## Tests
`go test ./...` with `initdb` and `postgres` (PostgreSQL 15+) in `PATH`: each test
starts a throwaway cluster on a Unix socket. The data in tests is made up.
