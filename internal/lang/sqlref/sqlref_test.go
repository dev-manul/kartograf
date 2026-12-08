package sqlref

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/dev-manul/kartograf/internal/core/model"
)

func scan(src string) (edges []string, tables []string) {
	fi := &model.FileIndex{}
	Attach(fi, []byte(src))
	for _, r := range fi.Refs {
		edges = append(edges, fmt.Sprintf("%s %s:%d", r.Kind, strings.TrimPrefix(r.To, "table#"), r.Line))
	}
	for _, s := range fi.Symbols {
		tables = append(tables, s.FQN)
	}
	sort.Strings(edges)
	return edges, tables
}

func TestStatements(t *testing.T) {
	edges, tables := scan(strings.Join([]string{
		/* 1 */ "$a = 'SELECT u.id, b.sum FROM users u",
		/* 2 */ "  LEFT JOIN `billing` b ON b.user_id = u.id",
		/* 3 */ "  WHERE u.id IN (select user_id from stats.clicks)';",
		/* 4 */ `$b = "INSERT INTO incomes (id) VALUES (1)";`,
		/* 5 */ `$c = "update users u set name = ?";`,
		/* 6 */ `$d = "DELETE FROM sessions WHERE id = ?";`,
		/* 7 */ `$e = "CREATE TABLE IF NOT EXISTS audit_log (id int)";`,
		/* 8 */ `$f = "ALTER TABLE users ADD COLUMN x int";`,
		/* 9 */ `$g = "SELECT * FROM {$table} JOIN " . self::T . " ON 1";`,
		/* 10 */ `$h = "SELECT x FROM unnest(arr) JOIN "public"."roles" r ON 1";`,
	}, "\n"))
	want := []string{
		"references billing:2", "references public.roles:10", "references stats.clicks:3", "references users:1",
		"writes incomes:4", "writes sessions:6", "writes users:5", "writes users:8",
	}
	if strings.Join(edges, "|") != strings.Join(want, "|") {
		t.Errorf("edges:\n got  %v\n want %v", edges, want)
	}
	if len(tables) != 1 || tables[0] != "table#audit_log" {
		t.Errorf("tables = %v", tables)
	}
}

// Text that only looks like SQL leaves nothing.
func TestLookAlikes(t *testing.T) {
	edges, tables := scan(strings.Join([]string{
		`import { select } from "d3"`,
		`// select the first row from the list and update it`,
		`msg := "Please select one. Results come from cache"`,
		"select {",
		"case v := <-ch: // read from channel",
		"}",
		`log("update the counter set aside")`,
		`s := "delete from the queue"`,
		`x := "insert into"`,
		`it("should truncate at separator")`,
		`q := "SELECT count() FROM %s WHERE at >= :from GROUP BY d"`,
		`q := "SELECT EXTRACT(HOUR FROM hour AT TIME ZONE 'UTC') AS h FROM (SELECT 1)"`,
		`row := db.QueryRow("SELECT 1")`,
		`log.Error("get from cache", err)`,
		`q := "WITH pairs AS (SELECT 1) SELECT a FROM pairs"`,
	}, "\n"))
	if len(edges) != 0 || len(tables) != 0 {
		t.Errorf("edges = %v, tables = %v", edges, tables)
	}
}

// An edge starts at the function around it.
func TestEnclosing(t *testing.T) {
	fi := &model.FileIndex{Symbols: []model.Symbol{
		{Kind: model.KindFunction, FQN: "pkg.Load()", Range: model.Range{StartLine: 1, EndLine: 3}},
	}}
	Attach(fi, []byte("func Load() {\n\tq := `SELECT id FROM users`\n}\n"))
	if len(fi.Refs) != 1 || fi.Refs[0].From != "pkg.Load()" || fi.Refs[0].To != "table#users" {
		t.Errorf("refs = %+v", fi.Refs)
	}
}
