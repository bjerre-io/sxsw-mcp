package mine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// lockCrew makes joining, leaving and inviting follow each other; false when it is gone.
func lockCrew(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	err := tx.QueryRow(ctx, `SELECT id FROM crews WHERE id = $1 FOR UPDATE`, id).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// lockMine locks the person's crew and checks that they are still in it.
func lockMine(ctx context.Context, tx pgx.Tx, sub string) (int64, error) {
	id, err := crewOf(ctx, tx, sub)
	if err != nil {
		return 0, err
	}
	if id == 0 {
		return 0, noCrew
	}
	if _, err := lockCrew(ctx, tx, id); err != nil {
		return 0, err
	}
	now, err := crewOf(ctx, tx, sub)
	if err == nil && now != id {
		err = noCrew
	}
	return id, err
}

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

// addMember puts the person in a crew; they can be in one only.
func addMember(ctx context.Context, tx pgx.Tx, crew int64, sub, as string) error {
	_, err := tx.Exec(ctx, `INSERT INTO crew_members (crew_id, sub, display_name) VALUES ($1, $2, $3)`, crew, sub, as)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" { // also when two devices do it at once
		return inACrew
	}
	return err
}

// NewCrew makes a crew with the person in it, called as by the others.
func NewCrew(ctx context.Context, tx pgx.Tx, sub, name, as string) error {
	name, err := checkText("name", name, 100)
	if err != nil {
		return err
	}
	if as, err = checkText("as", as, 60); err != nil {
		return err
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO crews (name, created_by) VALUES ($1, $2) RETURNING id`, name, sub).Scan(&id); err != nil {
		return err
	}
	return addMember(ctx, tx, id, sub, as)
}

// Leave takes the person out of their crew. Their lists are private again, the others'
// are out of reach, and links they sent stop working. The last one ends the crew.
func Leave(ctx context.Context, tx pgx.Tx, sub string) error {
	id, err := lockMine(ctx, tx, sub)
	if err != nil {
		return err
	}
	for _, sql := range []string{
		`UPDATE lists SET crew_id = NULL WHERE crew_id = $1 AND sub = $2`,
		`DELETE FROM crew_invites WHERE crew_id = $1 AND created_by = $2 AND used_at IS NULL`,
		`DELETE FROM crew_members WHERE crew_id = $1 AND sub = $2`,
	} {
		if _, err := tx.Exec(ctx, sql, id, sub); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `DELETE FROM crews c WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM crew_members WHERE crew_id = c.id)`, id)
	return err
}

func hash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Invite makes a join link's token, which is not kept and can't be shown again.
func Invite(ctx context.Context, tx pgx.Tx, sub string) (token string, expires time.Time, err error) {
	id, err := lockMine(ctx, tx, sub)
	if err != nil {
		return "", expires, err
	}
	if err := roomForInvite(ctx, tx, id, ""); err != nil {
		return "", expires, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", expires, err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	err = tx.QueryRow(ctx, `INSERT INTO crew_invites (token_hash, crew_id, created_by, expires)
		VALUES ($1, $2, $3, now() + $4::interval) RETURNING expires`, hash(token), id, sub, inviteLife).Scan(&expires)
	return token, expires, err
}

// Withdraw makes all the crew's unused invites stop working.
func Withdraw(ctx context.Context, tx pgx.Tx, sub string) error {
	id, err := lockMine(ctx, tx, sub)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `DELETE FROM crew_invites WHERE crew_id = $1 AND used_at IS NULL`, id)
	return err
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
func Join(ctx context.Context, tx pgx.Tx, sub, email, token, as string) error {
	as, err := checkText("as", as, 60)
	if err != nil {
		return err
	}
	var crew int64
	err = tx.QueryRow(ctx, `SELECT crew_id FROM crew_invites`+validInvite, hash(token)).Scan(&crew)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvite
	}
	if err != nil {
		return err
	}
	there, err := lockCrew(ctx, tx, crew)
	if err != nil {
		return err
	}
	// Again under the lock: somebody else may have used it meanwhile.
	tag, err := tx.Exec(ctx, `UPDATE crew_invites SET used_at = now()`+validInvite, hash(token))
	if err != nil {
		return err
	}
	if !there || tag.RowsAffected() == 0 {
		return ErrInvite
	}
	if _, err := tx.Exec(ctx, `DELETE FROM crew_invites WHERE crew_id = $1 AND email = nullif($2, '')`, crew, email); err != nil {
		return err
	}
	return addMember(ctx, tx, crew, sub, as)
}
