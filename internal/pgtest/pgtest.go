// Package pgtest starts a throwaway PostgreSQL cluster for tests (initdb + postgres
// from PATH, Unix socket only), with the roles the fleet creates: sxsw owns database
// sxsw, and sxsw_read is the query tool's login. Tests skip when PostgreSQL isn't installed.
package pgtest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Read turns Start's connection string into the one for role sxsw_read.
func Read(dsn string) string { return strings.Replace(dsn, "user=sxsw ", "user=sxsw_read ", 1) }

// Start returns a connection string for role sxsw on database sxsw.
func Start(t *testing.T) string {
	t.Helper()
	initdb, err := exec.LookPath("initdb")
	if err != nil {
		t.Skip("PostgreSQL (initdb) not in PATH")
	}
	dir := t.TempDir()
	data, sock := filepath.Join(dir, "data"), filepath.Join(dir, "s")
	os.Mkdir(sock, 0o700)
	if out, err := exec.Command(initdb, "-D", data, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--locale=C").CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v\n%s", err, out)
	}
	pg := exec.Command("postgres", "-D", data, "-k", sock, "-c", "listen_addresses=", "-c", "fsync=off")
	if os.Getenv("PGTEST_LOG") != "" {
		pg.Stderr = os.Stderr
	}
	if err := pg.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Process.Signal(os.Interrupt); pg.Wait() })

	admin := fmt.Sprintf("host=%s user=postgres dbname=postgres", sock)
	ctx := context.Background()
	var c *pgx.Conn
	for i := 0; ; i++ {
		if c, err = pgx.Connect(ctx, admin); err == nil {
			break
		}
		if i > 100 {
			t.Fatalf("postgres didn't start: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer c.Close(ctx)
	for _, q := range []string{
		"CREATE ROLE sxsw LOGIN",
		"CREATE ROLE sxsw_read LOGIN",
		"GRANT sxsw_read TO sxsw",
		"CREATE DATABASE sxsw OWNER sxsw",
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return fmt.Sprintf("host=%s user=sxsw dbname=sxsw", sock)
}
