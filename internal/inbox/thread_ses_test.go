package inbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type threadLookup struct {
	pgx.Tx
	candidates []string
	err        error
}

func (l *threadLookup) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	l.candidates = args[2].([]string)
	return l
}

func (l *threadLookup) Scan(dest ...any) error {
	*dest[0].(*[]string) = []string{"local@example.test"}
	return l.err
}

func TestManagedSESThreadReferences(t *testing.T) {
	ctx := context.Background()
	// No database lookup for empty, unrelated, or oversized IDs.
	for _, id := range []string{"", "other@example.test", strings.Repeat("a", 512) + "@amazonses.com"} {
		if _, err := threadReferences(ctx, nil, route{}, &ParsedEmail{InReplyTo: id}); err != nil {
			t.Fatal(err)
		}
	}
	p := &ParsedEmail{InReplyTo: "parent@AMAZONSES.COM"}
	for i := range 60 {
		p.References = append(p.References, fmt.Sprintf("%d@us-east-1.amazonses.com", i))
	}
	original := slices.Clone(p.References)
	tx := &threadLookup{}
	got, err := threadReferences(ctx, tx, route{}, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(tx.candidates) != 50 || tx.candidates[0] != p.InReplyTo || tx.candidates[1] != original[59] || tx.candidates[49] != original[11] {
		t.Fatalf("unexpected lookup candidates: %v", tx.candidates)
	}
	if !slices.Equal(p.References, original) || !slices.Equal(got, append(original, "local@example.test")) {
		t.Fatal("lookup did not preserve original references and add the local alias")
	}
	tx.err = errors.New("lookup failed")
	if _, err := threadReferences(ctx, tx, route{}, p); !errors.Is(err, tx.err) {
		t.Fatalf("lookup error: %v", err)
	}
}
