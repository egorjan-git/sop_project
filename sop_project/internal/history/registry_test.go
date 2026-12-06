package history

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestImportReviewedRegistry(t *testing.T) {
	dsn := os.Getenv("POSTGRES_TEST_URL")
	if dsn == "" {
		t.Skip("POSTGRES_TEST_URL is not set")
	}
	ctx := t.Context()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var dbName string
	if err := db.QueryRowContext(ctx, "SELECT current_database()").Scan(&dbName); err != nil || dbName != "sop_collector_test" {
		t.Fatalf("unexpected test database %q: %v", dbName, err)
	}

	zulipID := time.Now().UnixMicro()
	registry := fmt.Sprintf("roster-test-%d", zulipID)
	exec := func(ctx context.Context, query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Error(err)
		}
	}
	manualID, err := CreateStudent(ctx, db, "БИВ24")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		exec(cleanup, `DELETE FROM integration.student_sheet_links WHERE record_id IN
		    (SELECT record_id FROM integration.sheet_records WHERE spreadsheet_id = $1)`, registry)
		exec(cleanup, "DELETE FROM integration.sheet_records WHERE spreadsheet_id=$1", registry)
		exec(cleanup, "DELETE FROM public.sheet_snapshots WHERE spreadsheet_id=$1", registry)
		exec(cleanup, "DELETE FROM zulip.messages WHERE channel_id=$1", zulipID)
		exec(cleanup, "DELETE FROM zulip.channels WHERE channel_id=$1", zulipID)
		exec(cleanup, "DELETE FROM integration.zulip_student_links WHERE zulip_user_id=$1", zulipID)
		exec(cleanup, `WITH removed AS (
		    DELETE FROM integration.student_registry_ids WHERE registry=$1 RETURNING student_id
		) DELETE FROM integration.students WHERE student_id IN (SELECT student_id FROM removed) OR student_id=$2`,
			registry, manualID)
		exec(cleanup, "DELETE FROM zulip.users WHERE user_id=$1", zulipID)
	})
	exec(ctx, "INSERT INTO zulip.users (user_id, display_name) VALUES ($1,'Test')", zulipID)
	exec(ctx, "INSERT INTO zulip.channels (channel_id, name) VALUES ($1,'Test')", zulipID)
	exec(ctx, `INSERT INTO zulip.messages (message_id, author_id, channel_id, content, sent_at, source_url)
	    VALUES ($1,$1,$1,'Test message',now(),'https://example.org/msg')`, zulipID)
	exec(ctx, `INSERT INTO public.sheet_snapshots
	    (spreadsheet_id,sheet_id,spreadsheet_title,sheet_title,sheet_index,row_count,column_count,hidden,cells)
	    VALUES ($1,0,'Book','Sheet',0,4,1,false,'[
	      {"row":1,"column":1,"data":{"formattedValue":"Email"}},
	      {"row":2,"column":1,"data":{"formattedValue":"a@example.org"}},
	      {"row":3,"column":1,"data":{"formattedValue":"b@example.org"}},
	      {"row":4,"column":1,"data":{"formattedValue":"c@example.org"}}
	    ]')`, registry)
	if t.Failed() {
		t.FailNow()
	}

	tab := 0
	entry := func(id, email string) RegistryStudent {
		return RegistryStudent{ExternalID: id, Cohort: "БИВ24", Sheets: []RegistrySheet{
			{BookID: registry, SheetID: &tab, SheetMatch: SheetMatch{Column: 1, Value: email, HeaderRow: 1}},
		}}
	}
	first := entry("official-1", "a@example.org")
	first.StudentID = manualID
	first.ZulipUserIDs = []int64{zulipID}
	manifest := RegistryImport{Registry: registry, Students: []RegistryStudent{first, entry("official-2", "b@example.org")}}
	want := RegistryStats{Students: 2, ZulipLinks: 1, SheetLinks: 2}

	countMappings := func(expected int) {
		t.Helper()
		var count int
		err := db.QueryRowContext(ctx, "SELECT count(*) FROM integration.student_registry_ids WHERE registry=$1", registry).Scan(&count)
		if err != nil || count != expected {
			t.Fatalf("registry count=%d, expected=%d, err=%v", count, expected, err)
		}
	}
	checkImport := func(dryRun bool) {
		t.Helper()
		if got, err := ImportRegistry(ctx, db, manifest, dryRun); err != nil || got != want {
			t.Fatalf("dry_run=%t, stats=%+v, error=%v", dryRun, got, err)
		}
	}
	checkImport(true)
	countMappings(0)
	if _, err := LoadByZulipUser(ctx, db, zulipID); err == nil {
		t.Fatal("dry run persisted a Zulip link")
	}
	checkImport(false)
	checkImport(false)
	countMappings(2)
	got, err := LoadByZulipUser(ctx, db, zulipID)
	if err != nil || got.Student.ID != manualID || len(got.Messages) != 1 || got.Messages[0].ID != zulipID ||
		len(got.Records) != 1 || got.Records[0].Row != 2 || got.Records[0].Status != "confirmed" {
		t.Fatalf("unexpected history after reimport: %+v, error=%v", got, err)
	}

	conflict := RegistryImport{Registry: registry, Students: []RegistryStudent{
		entry("official-3", "c@example.org"), entry("official-4", "a@example.org"),
	}}
	if _, err := ImportRegistry(ctx, db, conflict, false); err == nil || !strings.Contains(err.Error(), "already confirmed for another student") {
		t.Fatalf("expected a row ownership conflict, got %v", err)
	}
	countMappings(2)
	var records int
	err = db.QueryRowContext(ctx, "SELECT count(*) FROM integration.sheet_records WHERE spreadsheet_id=$1", registry).Scan(&records)
	if err != nil || records != 2 {
		t.Fatalf("sheet records after failing batch=%d, error=%v", records, err)
	}
}
