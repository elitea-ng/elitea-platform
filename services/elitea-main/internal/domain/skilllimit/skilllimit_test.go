package skilllimit

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type fakeRow struct {
	value int
	err   error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*int) = r.value
	return nil
}

type fakeQuerier struct {
	lock  fakeRow
	count fakeRow
	sql   []string
}

func (q *fakeQuerier) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	q.sql = append(q.sql, sql)
	if strings.Contains(sql, "FOR UPDATE") {
		return q.lock
	}
	return q.count
}

func TestCheckRoom(t *testing.T) {
	cases := []struct {
		name     string
		lock     fakeRow
		count    fakeRow
		wantErr  error
		wantSeen int
	}{
		{"empty", fakeRow{value: 1}, fakeRow{value: 0}, nil, 0},
		{"one place left", fakeRow{value: 1}, fakeRow{value: MaxPerEntityVersion - 1}, nil, MaxPerEntityVersion - 1},
		{"full", fakeRow{value: 1}, fakeRow{value: MaxPerEntityVersion}, ErrLimitReached, MaxPerEntityVersion},
		{"over the cap already", fakeRow{value: 1}, fakeRow{value: MaxPerEntityVersion + 1}, ErrLimitReached, MaxPerEntityVersion + 1},
		{"missing version is left to the caller", fakeRow{err: pgx.ErrNoRows}, fakeRow{value: 0}, nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := &fakeQuerier{lock: tc.lock, count: tc.count}
			got, err := CheckRoom(context.Background(), q, `"p_2"`, 7, "agent")
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.wantSeen {
				t.Fatalf("attached = %d, want %d", got, tc.wantSeen)
			}
			if len(q.sql) != 2 || !strings.Contains(q.sql[0], "FOR UPDATE") {
				t.Fatalf("CheckRoom must lock the agent version before it counts, ran %q", q.sql)
			}
		})
	}
}

func TestCheckRoomReportsAFailedRead(t *testing.T) {
	boom := errors.New("boom")
	for _, q := range []*fakeQuerier{
		{lock: fakeRow{err: boom}},
		{lock: fakeRow{value: 1}, count: fakeRow{err: boom}},
	} {
		if _, err := CheckRoom(context.Background(), q, `"p_2"`, 7, "agent"); !errors.Is(err, boom) || errors.Is(err, ErrLimitReached) {
			t.Fatalf("err = %v, want the read failure and not the limit", err)
		}
	}
}

func TestMessageNamesTheCap(t *testing.T) {
	if !strings.Contains(Message(), "50") || !strings.Contains(strings.ToLower(Message()), "skill limit reached") {
		t.Fatalf("Message() = %q", Message())
	}
}
