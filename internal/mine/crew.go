package mine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
)

const (
	inviteLife = 7 * 24 * time.Hour
	maxInvites = 10 // unused ones per crew
)

// ErrInvite: the invite is unknown, used or expired. Which of them isn't told.
var ErrInvite = errors.New("this invite is not valid: it was used, has expired or never existed")

// Forbidden: the person may see it, but not do this to it.
type Forbidden string

func (e Forbidden) Error() string { return string(e) }

const (
	inACrew = Conflict("you are in a crew already: leave it first")
	noCrew  = Conflict("you are not in a crew")
)

// Member of a crew. The others' subjects aren't given out.
type Member struct {
	Name   string    `json:"name"`
	You    bool      `json:"you"`
	Joined time.Time `json:"joined"`
}

type Crew struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	Members []Member  `json:"members"` // in the order they joined
	Invites int       `json:"invites"` // that can still be used, for an address too
}

// Invited is what an invite shows before joining.
type Invited struct {
	Crew    string    `json:"crew"`
	From    string    `json:"from"`
	Members []string  `json:"members"`
	Expires time.Time `json:"expires"`
}

// crewOf returns the person's crew, 0 without one.
func crewOf(ctx context.Context, tx pgx.Tx, sub string) (id int64, err error) {
	err = tx.QueryRow(ctx, `SELECT crew_id FROM crew_members WHERE sub = $1`, sub).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return id, err
}

// membership is the person's crew at the version they read.
type membership struct {
	id      int64
	version int
}

// at starts every batch that depends on who is in the crew, or on its invites: joining,
// leaving, inviting and settling follow each other.
func (m membership) at() store.Stmt {
	return store.Stmt{SQL: `UPDATE crews SET version = version + 1 WHERE id = $1 AND version = $2`, Args: []any{m.id, m.version}, Must: true}
}

// myCrew returns the person's crew, noCrew without one.
func myCrew(ctx context.Context, tx pgx.Tx, sub string) (m membership, err error) {
	err = tx.QueryRow(ctx, `SELECT c.id, c.version FROM crews c JOIN crew_members m ON m.crew_id = c.id WHERE m.sub = $1`, sub).Scan(&m.id, &m.version)
	if errors.Is(err, pgx.ErrNoRows) {
		err = noCrew
	}
	return m, err
}

// crewNow is the crew the person $1 is in at the time of the write: enough where nothing
// else depends on it.
const crewNow = `(SELECT crew_id FROM crew_members WHERE sub = $1)`

func members(ctx context.Context, tx pgx.Tx, crew int64, sub string) ([]Member, error) {
	rows, err := tx.Query(ctx, `SELECT display_name, sub = $2, joined FROM crew_members WHERE crew_id = $1 ORDER BY joined, sub`, crew, sub)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Member])
}

// MyCrew returns the person's crew, nil without one.
func MyCrew(ctx context.Context, tx pgx.Tx, sub string) (*Crew, error) {
	id, err := crewOf(ctx, tx, sub)
	if err != nil || id == 0 {
		return nil, err
	}
	c := &Crew{ID: id}
	if err := tx.QueryRow(ctx, `SELECT name, created,
		(SELECT count(*) FROM crew_invites WHERE crew_id = c.id AND used_at IS NULL AND expires > now())
		FROM crews c WHERE id = $1`, id).Scan(&c.Name, &c.Created, &c.Invites); err != nil {
		return nil, err
	}
	c.Members, err = members(ctx, tx, id, sub)
	return c, err
}

func checkText(field, s string, max int) (string, error) {
	if s = strings.TrimSpace(s); s == "" || len([]rune(s)) > max {
		return "", items.Invalid(field + ": 1 to " + strconv.Itoa(max) + " characters")
	}
	return s, nil
}

// free: the person is in no crew; they can be in one only. When two devices join at once,
// the second finds out here at its next try.
func free(ctx context.Context, tx pgx.Tx, sub string) error {
	id, err := crewOf(ctx, tx, sub)
	if err == nil && id != 0 {
		err = inACrew
	}
	return err
}

// NewCrew makes a crew with the person in it, called as by the others.
func NewCrew(ctx context.Context, db store.DB, sub, name, as string) error {
	name, err := checkText("name", name, 100)
	if err != nil {
		return err
	}
	if as, err = checkText("as", as, 60); err != nil {
		return err
	}
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		if err := free(ctx, tx, sub); err != nil {
			return nil, err
		}
		ref := rand.Text()
		return []store.Stmt{
			stmt(`INSERT INTO crews (name, created_by, ref) VALUES ($1, $2, $3)`, name, sub, ref),
			stmt(`INSERT INTO crew_members (crew_id, sub, display_name) SELECT id, $2, $3 FROM crews WHERE ref = $1`, ref, sub, as),
		}, nil
	})
}

// Leave takes the person out of their crew. Their lists are private again, the others'
// are out of reach, and links they sent stop working. The last one ends the crew.
func Leave(ctx context.Context, db store.DB, sub string) error {
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		crew, err := myCrew(ctx, tx, sub)
		if err != nil {
			return nil, err
		}
		return []store.Stmt{
			crew.at(),
			stmt(`UPDATE lists SET crew_id = NULL, version = version + 1 WHERE crew_id = $1 AND sub = $2`, crew.id, sub),
			stmt(`DELETE FROM crew_invites WHERE crew_id = $1 AND created_by = $2 AND used_at IS NULL`, crew.id, sub),
			stmt(`DELETE FROM crew_members WHERE crew_id = $1 AND sub = $2`, crew.id, sub),
			stmt(`DELETE FROM crews WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM crew_members WHERE crew_id = $1)`, crew.id),
		}, nil
	})
}

func hash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Invite makes a join link's token, which is not kept and can't be shown again.
func Invite(ctx context.Context, db store.DB, sub string) (token string, expires time.Time, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", expires, err
	}
	token, expires = base64.RawURLEncoding.EncodeToString(raw), inviteEnds()
	err = db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		crew, err := myCrew(ctx, tx, sub)
		if err != nil {
			return nil, err
		}
		if err := roomForInvite(ctx, tx, crew.id, ""); err != nil {
			return nil, err
		}
		return []store.Stmt{crew.at(), stmt(`INSERT INTO crew_invites (token_hash, crew_id, created_by, expires) VALUES ($1, $2, $3, $4)`,
			hash(token), crew.id, sub, expires)}, nil
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expires, nil
}

// inviteEnds: of one made now, as exactly as the database keeps it.
func inviteEnds() time.Time { return time.Now().Add(inviteLife).Truncate(time.Microsecond) }

// Withdraw makes all the crew's unused invites stop working.
func Withdraw(ctx context.Context, db store.DB, sub string) error {
	return inCrew(ctx, db, sub, stmt(`DELETE FROM crew_invites WHERE crew_id = `+crewNow+` AND used_at IS NULL`, sub))
}

// inCrew writes for somebody who is in a crew, noCrew otherwise.
func inCrew(ctx context.Context, db store.DB, sub string, ss ...store.Stmt) error {
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		_, err := myCrew(ctx, tx, sub)
		return ss, err
	})
}

const validInvite = ` WHERE token_hash = $1 AND used_at IS NULL AND expires > now()`

// LookInvite shows who an invite is from, without using it.
func LookInvite(ctx context.Context, tx pgx.Tx, sub, token string) (*Invited, error) {
	var crew int64
	var by string
	v := &Invited{Members: []string{}}
	err := tx.QueryRow(ctx, `SELECT crew_id, created_by, expires FROM crew_invites`+validInvite, hash(token)).Scan(&crew, &by, &v.Expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvite
	}
	if err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `SELECT c.name, m.display_name FROM crews c JOIN crew_members m ON m.crew_id = c.id AND m.sub = $2
		WHERE c.id = $1`, crew, by).Scan(&v.Crew, &v.From); err != nil {
		return nil, err
	}
	ms, err := members(ctx, tx, crew, sub)
	for _, m := range ms {
		v.Members = append(v.Members, m.Name)
	}
	return v, err
}

// Join uses a link: it works once, and only if the person ends up in the crew. An invite
// of the same crew for their address (email, see invites.go) is over then too.
func Join(ctx context.Context, db store.DB, sub, email, token, as string) error {
	return join(ctx, db, sub, as, validInvite, []any{hash(token)}, func(crew int64) []store.Stmt {
		return []store.Stmt{
			{SQL: `UPDATE crew_invites SET used_at = now()` + validInvite, Args: []any{hash(token)}, Must: true},
			stmt(`DELETE FROM crew_invites WHERE crew_id = $1 AND email = nullif($2, '')`, crew, email),
		}
	})
}

// join puts the person in the crew of an invite, found by where. use uses it up, which has
// to find it again: of two at the same time, the second is told at its next try.
func join(ctx context.Context, db store.DB, sub, as, where string, args []any, use func(crew int64) []store.Stmt) error {
	as, err := checkText("as", as, 60)
	if err != nil {
		return err
	}
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		var crew membership
		err := tx.QueryRow(ctx, `SELECT crew_id, (SELECT version FROM crews WHERE id = crew_id) FROM crew_invites`+where, args...).Scan(&crew.id, &crew.version)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrInvite
		}
		if err != nil {
			return nil, err
		}
		if err := free(ctx, tx, sub); err != nil {
			return nil, err
		}
		return slices.Concat([]store.Stmt{crew.at()}, use(crew.id),
			[]store.Stmt{stmt(`INSERT INTO crew_members (crew_id, sub, display_name) VALUES ($1, $2, $3)`, crew.id, sub, as)}), nil
	})
}
