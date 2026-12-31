package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/encstore/encstoretest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectkeys"
)

// noKeysDB answers every count of project keys with none, as a database does
// before the first project key.
type noKeysDB struct{}

type noKeysRow struct{}

func (noKeysRow) Scan(dest ...any) error {
	switch len(dest) {
	case 3: // the census of the start check
		*(dest[0].(*int64)) = 0
	case 1: // the question of the census: is there any key
		*(dest[0].(*bool)) = false
	}
	return nil
}

func (noKeysDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &censusRows{}, nil
}

func (noKeysDB) QueryRow(context.Context, string, ...any) pgx.Row { return noKeysRow{} }
func (noKeysDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("not used")
}

// The store that ships (withObjectEncryption) is a wrapper in BOTH modes. With the
// setting off a replica that has no root still never serves the stored bytes of an
// encrypted file, writes plain bytes as before, and reads plain files as before.
func TestTheShippedWiringWrapsTheStoreWhenTheSettingIsOff(t *testing.T) {
	t.Setenv(objectkeys.ModeEnv, "off")
	backend := encstoretest.New()
	// A file that another replica, switched on, wrote.
	writer, err := encstore.New(backend, encstoretest.NewKeys(), encstore.Options{EncryptWrites: true})
	if err != nil {
		t.Fatal(err)
	}
	project := objectids.ProjectIDFromTestNumber(3)
	secret, err := storage.NewObjectRef(project.String(), "chat-attachments", "s.txt")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("the content of an encrypted file")
	if _, err := writer.Put(context.Background(), secret, bytes.NewReader(body), storage.PutOptions{ContentLength: int64(len(body))}); err != nil {
		t.Fatal(err)
	}

	wrapped, err := withObjectEncryption(context.Background(), backend, noKeysDB{}, nil, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("off must start: %v", err)
	}
	if _, ok := wrapped.(*encstore.Store); !ok {
		t.Fatalf("the store is %T, want the encrypting store also when the setting is off", wrapped)
	}
	reader, _, err := wrapped.Get(context.Background(), secret, nil)
	if err == nil {
		_ = reader.Close()
		t.Fatal("an encrypted file was served by a replica that cannot decrypt it")
	}
	if stored, _ := backend.Raw(secret); bytes.Contains(stored, body) {
		t.Fatal("the test file is not encrypted")
	}

	// New files are written as before.
	plain, _ := storage.NewObjectRef(project.String(), "chat-attachments", "p.txt")
	if _, err := wrapped.Put(context.Background(), plain, bytes.NewReader(body), storage.PutOptions{ContentLength: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if stored, _ := backend.Raw(plain); !bytes.Equal(stored, body) {
		t.Fatal("off must write the bytes it was given")
	}
	got, _, err := wrapped.Get(context.Background(), plain, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = got.Close() }()
	if read, _ := io.ReadAll(got); !bytes.Equal(read, body) {
		t.Fatal("a plain file reads as before")
	}
}

func TestTheShippedWiringRefusesOnWithoutARoot(t *testing.T) {
	t.Setenv(objectkeys.ModeEnv, "on")
	if _, err := withObjectEncryption(context.Background(), encstoretest.New(), noKeysDB{}, nil, nil, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("on without the vault key ring must stop the start")
	}
}

// keysDB answers the sample query of the start check with one project key.
type keysDB struct{ noKeysDB }

type censusRows struct {
	rows [][]any
	at   int
}

func (r *censusRows) Close()                                       {}
func (r *censusRows) Err() error                                   { return nil }
func (r *censusRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *censusRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *censusRows) TypeMap() *pgtype.Map                         { return nil }
func (r *censusRows) Conn() *pgx.Conn                              { return nil }
func (r *censusRows) RawValues() [][]byte                          { return nil }
func (r *censusRows) Values() ([]any, error)                       { return r.rows[r.at-1], nil }
func (r *censusRows) Next() bool {
	r.at++
	return r.at <= len(r.rows)
}

func (r *censusRows) Scan(dest ...any) error {
	for i, v := range r.rows[r.at-1] {
		switch d := dest[i].(type) {
		case *string:
			*d = v.(string)
		case *int32:
			*d = v.(int32)
		case *int64:
			*d = v.(int64)
		case *[]byte:
			*d = v.([]byte)
		}
	}
	return nil
}

func (keysDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &censusRows{rows: [][]any{{objectkeys.ProviderRing, "k1", objectids.ProjectIDFromTestNumber(1).String(), int32(1), []byte("x"), int64(1)}}}, nil
}

// With the setting off and project keys present, a replica that cannot open them
// does not start: encrypted files could not be read, and the message says so. (With
// a root that opens them it starts, reads and refuses new private files; that is
// proven where the store and the start check are, in encstore and objectkeys.)
func TestOffWithKeysAndNoRootDoesNotStart(t *testing.T) {
	t.Setenv(objectkeys.ModeEnv, "off")
	_, err := withObjectEncryption(context.Background(), encstoretest.New(), keysDB{}, nil, nil, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Fatal("off with project keys and no root must stop the start")
	}
}
