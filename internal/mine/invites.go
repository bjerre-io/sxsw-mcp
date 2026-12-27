package mine

import (
	"context"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Invites for an address (docver sxsw-web changes/invite-by-mail.md). Everywhere here,
// email is the address of the person who asks, lower case, and empty unless Rauthy has
// checked that it is theirs. Another person's invite is answered as one that isn't there.

// OpenInvite is one that can still be used, as the crew sees it.
type OpenInvite struct {
	ID      int64     `json:"id"`
	Email   *string   `json:"email"` // null: a join link
	Expires time.Time `json:"expires"`
}

// ForMe is an invite for the person's address.
type ForMe struct {
	ID int64 `json:"id"`
	Invited
}

// Address checks what was typed. It says nothing about whether anybody has it.
func Address(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || len(s) > 254 || !strings.Contains(s[strings.LastIndex(s, "@")+1:], ".") {
		return "", items.Invalid("email: that is not a mail address")
	}
	return s, nil
}

// roomForInvite: whether the crew may have another one open, besides the one for the
// address but.
func roomForInvite(ctx context.Context, tx pgx.Tx, crew int64, but string) error {
	var open int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM crew_invites WHERE crew_id = $1 AND used_at IS NULL AND expires > now()
		AND (email IS NULL OR email <> $2)`, crew, but).Scan(&open); err != nil {
		return err
	}
	if open >= maxInvites {
		return Conflict("there are " + strconv.Itoa(maxInvites) + " unused invites: withdraw them first")
	}
	return nil
}

// InviteAddress invites who signs in with the address. Again for the same one: its time
// starts anew.
func InviteAddress(ctx context.Context, db store.DB, sub, own, to string) (inv OpenInvite, err error) {
	if to, err = Address(to); err != nil {
		return inv, err
	}
	if to == own {
		return inv, items.Invalid("email: that is your own address")
	}
	inv = OpenInvite{Email: &to, Expires: inviteEnds()}
	var crew membership
	if err := db.Change(ctx, func(tx pgx.Tx) (_ []store.Stmt, err error) {
		if crew, err = myCrew(ctx, tx, sub); err != nil {
			return nil, err
		}
		if err := roomForInvite(ctx, tx, crew.id, to); err != nil {
			return nil, err
		}
		return []store.Stmt{crew.at(), stmt(`INSERT INTO crew_invites (email, crew_id, created_by, expires) VALUES ($1, $2, $3, $4)
			ON CONFLICT (crew_id, email) DO UPDATE SET created_by = excluded.created_by, expires = excluded.expires`, to, crew.id, sub, inv.Expires)}, nil
	}); err != nil {
		return OpenInvite{}, err
	}
	err = db.Read(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT id FROM crew_invites WHERE crew_id = $1 AND email = $2`, crew.id, to).Scan(&inv.ID)
	})
	return inv, err
}

// OpenInvites lists what the person's crew has open, the last made first.
func OpenInvites(ctx context.Context, tx pgx.Tx, sub string) ([]OpenInvite, error) {
	rows, err := tx.Query(ctx, `SELECT i.id, i.email, i.expires FROM crew_invites i JOIN crew_members m ON m.crew_id = i.crew_id AND m.sub = $1
		WHERE i.used_at IS NULL AND i.expires > now() ORDER BY i.id DESC`, sub)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OpenInvite])
}

// WithdrawOne makes one of the crew's invites stop working; fine when it is gone already.
func WithdrawOne(ctx context.Context, db store.DB, sub string, invite int64) error {
	return inCrew(ctx, db, sub, stmt(`DELETE FROM crew_invites WHERE crew_id = `+crewNow+` AND id = $2 AND used_at IS NULL`, sub, invite))
}

const mineToUse = ` WHERE id = $1 AND email = nullif($2, '') AND expires > now()`

// InvitesForMe lists the crews that invite the person's address, but for the one they are in.
func InvitesForMe(ctx context.Context, tx pgx.Tx, sub, email string) ([]ForMe, error) {
	out := []ForMe{}
	if email == "" {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT i.id, c.name, m.display_name, i.expires,
			array(SELECT display_name FROM crew_members WHERE crew_id = c.id ORDER BY joined, sub)
		FROM crew_invites i JOIN crews c ON c.id = i.crew_id JOIN crew_members m ON m.crew_id = c.id AND m.sub = i.created_by
		WHERE i.email = $1 AND i.expires > now() AND NOT EXISTS (SELECT 1 FROM crew_members WHERE crew_id = c.id AND sub = $2)
		ORDER BY i.id DESC`, email, sub)
	if err != nil {
		return nil, err
	}
	var f ForMe
	_, err = pgx.ForEachRow(rows, []any{&f.ID, &f.Crew, &f.From, &f.Expires, &f.Members}, func() error {
		out = append(out, f)
		f.Members = nil
		return nil
	})
	return out, err
}

// JoinInvited uses the invite for the person's address.
func JoinInvited(ctx context.Context, db store.DB, sub, email string, invite int64, as string) error {
	return join(ctx, db, sub, as, mineToUse, []any{invite, email}, func(int64) []store.Stmt {
		return []store.Stmt{{SQL: `DELETE FROM crew_invites` + mineToUse, Args: []any{invite, email}, Must: true}}
	})
}

// Decline deletes the invite for the person's address.
func Decline(ctx context.Context, db store.DB, email string, invite int64) error {
	return db.Change(ctx, func(tx pgx.Tx) ([]store.Stmt, error) {
		var there bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM crew_invites`+mineToUse+`)`, invite, email).Scan(&there); err != nil {
			return nil, err
		}
		if !there {
			return nil, ErrInvite
		}
		return []store.Stmt{stmt(`DELETE FROM crew_invites`+mineToUse, invite, email)}, nil
	})
}

// ForgetAddresses deletes the invites for an address that are over for a day.
func ForgetAddresses(ctx context.Context, db *pgxpool.Pool) (int64, error) {
	tag, err := db.Exec(ctx, `DELETE FROM crew_invites WHERE email IS NOT NULL AND expires < now() - interval '1 day'`)
	return tag.RowsAffected(), err
}
