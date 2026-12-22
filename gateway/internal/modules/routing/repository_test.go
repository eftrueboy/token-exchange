package routing

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// fakeRow implements pgx.Row by applying scan to caller-provided destinations.
type fakeRow struct {
	scan func(dest ...any) error
}

func (r *fakeRow) Scan(dest ...any) error { return r.scan(dest...) }

// fakeQuerier implements database.Querier. Only QueryRow is expected by the
// repository; Query exists to satisfy the interface and fails loudly if used.
type fakeQuerier struct {
	row           *fakeRow
	queryRowCalls int
	sql           string
	args          []any
}

func (q *fakeQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query call")
}

func (q *fakeQuerier) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	q.queryRowCalls++
	q.sql = sql
	q.args = args
	return q.row
}

func TestPostgresRepositoryLookupAliasQueryAndScan(t *testing.T) {
	row := &fakeRow{scan: func(dest ...any) error {
		if len(dest) != 2 {
			t.Fatalf("Scan destinations = %d, want 2", len(dest))
		}
		provider, ok := dest[0].(*string)
		if !ok {
			t.Fatalf("dest[0] type = %T, want *string", dest[0])
		}
		upstream, ok := dest[1].(*string)
		if !ok {
			t.Fatalf("dest[1] type = %T, want *string", dest[1])
		}
		*provider = "tokenhub"
		*upstream = "hy4"
		return nil
	}}
	q := &fakeQuerier{row: row}

	got, err := NewPostgresRepository(q).LookupAlias(context.Background(), "chat-default")
	if err != nil {
		t.Fatalf("LookupAlias error = %v, want nil", err)
	}
	if got != (Alias{Provider: "tokenhub", UpstreamModel: "hy4"}) {
		t.Fatalf("Alias = %+v, want tokenhub/hy4", got)
	}
	if q.queryRowCalls != 1 {
		t.Fatalf("QueryRow called %d times, want 1", q.queryRowCalls)
	}
	if q.sql != lookupAliasSQL {
		t.Fatalf("SQL = %q, want %q", q.sql, lookupAliasSQL)
	}
	for _, part := range []string{"model_aliases", "alias = $1", "enabled=TRUE", "provider", "upstream_model"} {
		if !strings.Contains(q.sql, part) {
			t.Errorf("SQL %q missing %q", q.sql, part)
		}
	}
	if len(q.args) != 1 || q.args[0] != "chat-default" {
		t.Fatalf("args = %v, want [chat-default]", q.args)
	}
}

func TestPostgresRepositoryLookupAliasReturnsScanErrorUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "no rows", err: pgx.ErrNoRows},
		{name: "database failure", err: errors.New("connection reset")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &fakeQuerier{row: &fakeRow{scan: func(...any) error { return tc.err }}}

			got, err := NewPostgresRepository(q).LookupAlias(context.Background(), "missing")
			if err != tc.err {
				t.Fatalf("error = %v, want the identical scan error %v", err, tc.err)
			}
			if got != (Alias{}) {
				t.Fatalf("Alias = %+v, want zero value", got)
			}
		})
	}
}
