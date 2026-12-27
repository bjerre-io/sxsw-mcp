package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bjerre-io/sxsw-mcp/internal/items"
	"github.com/bjerre-io/sxsw-mcp/internal/mine"
	"github.com/bjerre-io/sxsw-mcp/internal/store"
	"github.com/jackc/pgx/v5"
)

// T-79 to T-82 of docver sxsw-web qa/test-plan: what two people or devices do at once.
// Each has read before any of them writes, so that they really meet.
func TestAtOnce(t *testing.T) {
	_, pool := setup(t)
	seedModes(t, pool)
	ctx := context.Background()
	db := store.DB{Pool: pool, Limit: 5 * time.Second}
	atOnce := func(fs ...func(store.DB) error) []error {
		t.Helper()
		var read, done sync.WaitGroup
		read.Add(len(fs))
		errs := make([]error, len(fs))
		for i, f := range fs {
			done.Go(func() {
				var once sync.Once
				held := db
				held.Hold = func() { once.Do(func() { read.Done(); read.Wait() }) }
				errs[i] = f(held)
			})
		}
		all := make(chan struct{})
		go func() { done.Wait(); close(all) }()
		select {
		case <-all:
		case <-time.After(20 * time.Second):
			t.Fatal("one of them had nothing to write, or they wait for each other")
		}
		return errs
	}
	ok := func(errs ...error) {
		t.Helper()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		ok(err)
	}
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		ok(pool.QueryRow(ctx, sql, args...).Scan(&n))
		return n
	}
	rows, err := pool.Query(ctx, `SELECT id FROM artists WHERE year = 2027 ORDER BY name`) // Ada Bram Cleo Dana Ezra Finn
	ok(err)
	acts, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	ok(err)
	itemsOf := func(list int64) []int64 {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT item_id FROM list_items WHERE list_id = $1 ORDER BY rank`, list)
		ok(err)
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		ok(err)
		if n := count(`SELECT count(*) FROM (SELECT rank, row_number() OVER (ORDER BY rank) AS n FROM list_items WHERE list_id = $1) x WHERE rank <> n`, list); n != 0 {
			t.Fatalf("list %d: the ranks have gaps or doubles", list)
		}
		return ids
	}
	rock := items.Filter{Picks: []items.Pick{{Genre: "Rock"}}}
	const rounds = 8

	for round := range rounds {
		t.Run(fmt.Sprint("T-79 one list, two devices ", round), func(t *testing.T) {
			list, err := mine.Create(ctx, db, "u1", 2027, "music", "", rock)
			ok(err)
			had := itemsOf(list)
			name := "Ours"
			ok(atOnce(
				func(db store.DB) error { return mine.Update(ctx, db, "u1", list, mine.Change{Remove: had[:1]}) },
				func(db store.DB) error { return mine.Update(ctx, db, "u1", list, mine.Change{Add: acts[2:3]}) },
				func(db store.DB) error { return mine.Update(ctx, db, "u1", list, mine.Change{Name: &name}) },
			)...)
			if got, want := itemsOf(list), append(slices.Clone(had[1:]), acts[2]); !slices.Equal(got, want) {
				t.Fatalf("items %v, want %v", got, want)
			}
			if count(`SELECT count(*) FROM lists WHERE id = $1 AND name = 'Ours'`, list) != 1 {
				t.Fatal("the name is lost")
			}
		})
	}

	t.Run("T-80 twelve phones, one new act", func(t *testing.T) {
		list, err := mine.Create(ctx, db, "u9", 2027, "music", "", items.Filter{Picks: []items.Pick{{Listed: "post-punk"}}})
		ok(err)
		for round := range rounds {
			exec(`INSERT INTO artists (year, name, genre) VALUES (2027, $1, 'Post-Punk')`, fmt.Sprint("New ", round))
			had := len(itemsOf(list))
			var fs []func(store.DB) error
			for i := range 12 {
				fs = append(fs, func(db store.DB) error { return mine.Fill(ctx, db, "u9", []int64{0, list}[i%2]) })
			}
			ok(atOnce(fs...)...)
			if got := itemsOf(list); len(got) != had+1 {
				t.Fatalf("%d items, want %d", len(got), had+1)
			}
		}
	})

	exec(`INSERT INTO parties (year, name, source_key, source) VALUES (2027, 'Bill', 'race-bill', 'test')`)
	exec(`INSERT INTO lineup (party_id, artist_name, set_order) SELECT p.id, a.name, a.n FROM parties p,
		(VALUES ('Ada Post', 1), ('Bram Punk', 2)) a (name, n) WHERE p.source_key = 'race-bill'`)
	bill := int64(count(`SELECT id FROM parties WHERE source_key = 'race-bill'`))
	crew := func(as ...string) {
		t.Helper()
		exec(`DELETE FROM crews`)
		ok(mine.NewCrew(ctx, db, as[0], "Us", as[0]))
		for _, p := range as[1:] {
			token, _, err := mine.Invite(ctx, db, as[0])
			ok(err, mine.Join(ctx, db, p, "", token, p))
		}
	}
	for round := range rounds {
		t.Run(fmt.Sprint("T-80 two taps ", round), func(t *testing.T) {
			crew("u1", "u2")
			_, err := mine.Rate(ctx, db, "u2", "artist", acts[0], new(string("must")), nil, nil, false)
			ok(err)
			exec(`DELETE FROM lists WHERE made_for IS NOT NULL`)
			for _, tap := range []func(store.DB) (int64, error){
				func(db store.DB) (int64, error) { return mine.ShowcaseList(ctx, db, "u1", bill, "rest") },
				func(db store.DB) (int64, error) { return mine.WaitingList(ctx, db, "u1", 2027, "music") },
			} {
				for range 2 { // making it, then bringing it up to date
					ids := make([]int64, 3)
					var fs []func(store.DB) error
					for i := range ids {
						fs = append(fs, func(db store.DB) (err error) { ids[i], err = tap(db); return err })
					}
					ok(atOnce(fs...)...)
					if ids[0] == 0 || ids[0] != ids[1] || ids[0] != ids[2] || len(itemsOf(ids[0])) == 0 {
						t.Fatalf("lists %v", ids)
					}
				}
			}
			if n := count(`SELECT count(*) FROM lists WHERE made_for IS NOT NULL`); n != 2 {
				t.Fatalf("%d lists, want 2", n)
			}
		})

		t.Run(fmt.Sprint("T-81 crews ", round), func(t *testing.T) {
			// One link, two people.
			crew("u1")
			token, _, err := mine.Invite(ctx, db, "u1")
			ok(err)
			join := func(p string) func(store.DB) error {
				return func(db store.DB) error { return mine.Join(ctx, db, p, "", token, p) }
			}
			errs := atOnce(join("u2"), join("u3"))
			if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), mine.ErrInvite) {
				t.Fatalf("one link, two people: %v", errs)
			}
			// One person with two devices.
			crew("u1")
			token, _, err = mine.Invite(ctx, db, "u1")
			ok(err)
			errs = atOnce(join("u2"), func(db store.DB) error { return mine.NewCrew(ctx, db, "u2", "Mine", "u2") })
			if (errs[0] == nil) == (errs[1] == nil) || !errors.As(errors.Join(errs...), new(mine.Conflict)) {
				t.Fatalf("one person, two crews: %v", errs)
			}
			// The last one leaves while somebody joins: the link went with them, or stands.
			crew("u1")
			token, _, err = mine.Invite(ctx, db, "u1")
			ok(err)
			errs = atOnce(join("u2"), func(db store.DB) error { return mine.Leave(ctx, db, "u1") })
			ok(errs[1])
			if n := count(`SELECT count(*) FROM crew_members`); errs[0] == nil && n != 1 || errs[0] != nil && (n != 0 || !errors.Is(errs[0], mine.ErrInvite)) {
				t.Fatalf("joining while the last one leaves: %v, %d members", errs[0], n)
			}
			if n := count(`SELECT count(*) FROM crews c WHERE NOT EXISTS (SELECT 1 FROM crew_members WHERE crew_id = c.id)`); n != 0 {
				t.Fatal("a crew without members")
			}
			// Never more than ten open, however they come.
			crew("u1", "u2")
			for range 8 {
				_, _, err := mine.Invite(ctx, db, "u1")
				ok(err)
			}
			var fs []func(store.DB) error
			for i := range 5 {
				fs = append(fs, func(db store.DB) error { _, _, err := mine.Invite(ctx, db, []string{"u1", "u2"}[i%2]); return err })
			}
			made := 0
			for _, err := range atOnce(fs...) {
				if err == nil {
					made++
				} else if !errors.As(err, new(mine.Conflict)) {
					t.Fatal(err)
				}
			}
			if n := count(`SELECT count(*) FROM crew_invites WHERE used_at IS NULL`); made != 2 || n != 10 {
				t.Fatalf("%d more invites, %d open", made, n)
			}
		})

		t.Run(fmt.Sprint("T-82 sharing while leaving ", round), func(t *testing.T) {
			crew("u1", "u2")
			list, err := mine.Create(ctx, db, "u1", 2027, "music", "", rock)
			ok(err)
			yes := true
			errs := atOnce(
				func(db store.DB) error { return mine.Update(ctx, db, "u1", list, mine.Change{Shared: &yes}) },
				func(db store.DB) error { return mine.Leave(ctx, db, "u1") })
			if ok(errs[1]); errs[0] != nil && !errors.As(errs[0], new(mine.Conflict)) {
				t.Fatal(errs[0])
			}
			if n := count(`SELECT count(*) FROM lists WHERE id = $1 AND crew_id IS NOT NULL`, list); n != 0 {
				t.Fatal("still shared")
			}
		})

		t.Run(fmt.Sprint("a session on a TV ", round), func(t *testing.T) {
			crew("u1", "u2")
			exec(`DELETE FROM tvs`)
			exec(`INSERT INTO tvs (sub, name, screen_id) VALUES ('u1', 'Den', 'race')`)
			tv := int64(count(`SELECT id FROM tvs`))
			ok(mine.Lead(ctx, db, "u1", 2027, "music", acts[0], acts[:4], true), mine.SessionOnTV(ctx, db, "u1", &tv))
			next := func(p string) func(store.DB) error {
				return func(db store.DB) error { _, err := mine.MoveSession(ctx, db, p, "next", acts[0]); return err }
			}
			errs := atOnce(next("u1"), next("u2"))
			if (errs[0] == nil) == (errs[1] == nil) || !errors.As(errors.Join(errs...), new(mine.Conflict)) {
				t.Fatalf("two taps on next: %v", errs)
			}
			if at := int64(count(`SELECT item_id FROM crew_sessions`)); at != acts[1] {
				t.Fatalf("at %d, want %d", at, acts[1])
			}
			// Ended while somebody takes it over: theirs stays, or it came first and is ended.
			errs = atOnce(
				func(db store.DB) error { return mine.EndSession(ctx, db, "u1") },
				func(db store.DB) error { return mine.Lead(ctx, db, "u2", 2027, "music", acts[2], nil, true) })
			ok(errs[1])
			if n := count(`SELECT count(*) FROM crew_sessions WHERE leader = 'u2'`); n != 1 {
				t.Fatalf("what u2 started is gone; ending it: %v", errs[0])
			}
		})
	}
}

// T-83: the portable packages ask for no lock.
func TestNoLocks(t *testing.T) {
	lock := regexp.MustCompile(`(?i)\bFOR\s+(NO\s+KEY\s+|KEY\s+)?(UPDATE|SHARE)\b|SKIP\s+LOCKED|advisory|LOCK\s+TABLE`)
	for _, pkg := range []string{"mine", "items", "api", "parties"} {
		files, err := filepath.Glob("../../internal/" + pkg + "/*.go")
		if err != nil || len(files) == 0 {
			t.Fatal(pkg, err)
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if at := lock.FindIndex(b); at != nil && !strings.HasSuffix(f, "_test.go") {
				t.Errorf("%s:%d: %s", f, 1+strings.Count(string(b[:at[0]]), "\n"), b[at[0]:at[1]])
			}
		}
	}
}
