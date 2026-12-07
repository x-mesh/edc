package edc

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fileSQLiteMake는 같은 driver로 테이블 두 개가 있는 데이터베이스를 만들고 연결을 닫는다. wal이면 journal_mode=WAL이다.
func fileSQLiteMake(t *testing.T, dir, name string, wal bool) string {
	t.Helper()
	path := filepath.Join(dir, name)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	statements := []string{"CREATE TABLE users (id INTEGER)", "CREATE TABLE orders (id INTEGER)", "INSERT INTO users VALUES (1)"}
	if wal {
		statements = append([]string{"PRAGMA journal_mode=WAL"}, statements...)
		statements = append(statements, "PRAGMA wal_checkpoint(TRUNCATE)")
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return path
}

func fileSQLiteList(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func fileSQLiteRun(t *testing.T, path string) Result {
	t.Helper()
	fileTestInspectors(t, fileSQLiteInspector())
	_, report := fileTestJSON(t, nil, path)
	return fileTestOne(t, report)
}

func TestFileSQLiteRollbackJournal(t *testing.T) {
	dir := t.TempDir()
	path := fileSQLiteMake(t, dir, "app.db", false)
	result := fileSQLiteRun(t, path)
	if result.Metrics["sqlite_journal_mode"] != "rollback" || result.Metrics["sqlite_encoding"] != "UTF-8" {
		t.Fatalf("header facts: %+v", result.Metrics)
	}
	if size, _ := result.Metrics["sqlite_page_size"].(float64); size != 4096 {
		t.Fatalf("page size: %+v", result.Metrics["sqlite_page_size"])
	}
	tables, _ := result.Metrics["sqlite_tables"].([]interface{})
	if len(tables) != 2 || tables[0] != "orders" || tables[1] != "users" || result.Metrics["sqlite_tables_total"] != float64(2) {
		t.Fatalf("tables: %+v", result.Metrics)
	}
	if len(result.Warnings) != 0 {
		t.Fatalf("warnings: %v", result.Warnings)
	}
}

func TestFileSQLiteWALAfterCheckpoint(t *testing.T) {
	dir := t.TempDir()
	path := fileSQLiteMake(t, dir, "app.db", true)
	result := fileSQLiteRun(t, path)
	if result.Metrics["sqlite_journal_mode"] != "wal" {
		t.Fatalf("journal mode: %+v", result.Metrics)
	}
	if len(result.Warnings) != 0 {
		t.Fatalf("a checkpointed database has no pending -wal: %v", result.Warnings)
	}
}

func TestFileSQLiteWALPendingFileWarns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE t (id INTEGER)", "INSERT INTO t VALUES (1)"} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Skipf("no pending -wal file: %v", err)
	}
	result := fileSQLiteRun(t, path)
	if result.Metrics["sqlite_journal_mode"] != "wal" || len(result.Warnings) == 0 || !strings.Contains(strings.Join(result.Warnings, "\n"), "-wal") {
		t.Fatalf("expected a stale table list warning: %v %+v", result.Warnings, result.Metrics)
	}
	if result.Status != StatusWarn {
		t.Fatalf("status: %v", result.Status)
	}
}

func TestFileSQLiteLeavesNoFilesBehind(t *testing.T) {
	dir := t.TempDir()
	path := fileSQLiteMake(t, dir, "app.db", false)
	before := fileSQLiteList(t, dir)
	fileSQLiteRun(t, path)
	if after := fileSQLiteList(t, dir); !slices.Equal(before, after) {
		t.Fatalf("directory changed: %v -> %v", before, after)
	}
}

func TestFileSQLiteReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	path := fileSQLiteMake(t, dir, "app.db", true)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	before := fileSQLiteList(t, dir)
	result := fileSQLiteRun(t, path)
	if tables, _ := result.Metrics["sqlite_tables"].([]interface{}); len(tables) != 2 {
		t.Fatalf("tables: %+v warnings %v", result.Metrics, result.Warnings)
	}
	if after := fileSQLiteList(t, dir); !slices.Equal(before, after) {
		t.Fatalf("directory changed: %v -> %v", before, after)
	}
}

func TestFileSQLiteExclusiveLockDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	path := fileSQLiteMake(t, dir, "app.db", false)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result := fileSQLiteRun(t, path)
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("took %v under an exclusive lock", elapsed)
	}
	if tables, _ := result.Metrics["sqlite_tables"].([]interface{}); len(tables) != 2 {
		t.Fatalf("tables: %+v warnings %v", result.Metrics, result.Warnings)
	}
}

func TestFileSQLiteHeaderWithRandomBody(t *testing.T) {
	dir := t.TempDir()
	content := make([]byte, 8192)
	copy(content, "SQLite format 3\x00")
	content[16], content[17], content[18], content[19] = 0x10, 0x00, 1, 1
	content[56+3] = 1
	for index := 100; index < len(content); index++ {
		content[index] = byte(index*131 + 7)
	}
	path := fileTestWrite(t, dir, "broken.db", content)
	result := fileSQLiteRun(t, path)
	if result.Metrics["sqlite_journal_mode"] != "rollback" {
		t.Fatalf("header facts must stay: %+v", result.Metrics)
	}
	if !strings.Contains(strings.Join(result.Warnings, "\n"), "tables not readable") || result.Status != StatusWarn {
		t.Fatalf("warnings: %v status %v", result.Warnings, result.Status)
	}
	if _, ok := result.Metrics["sqlite_tables"]; ok {
		t.Fatalf("no table list expected: %+v", result.Metrics)
	}
}

func TestFileSQLiteTableListIsCapped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "many.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for index := 0; index < 60; index++ {
		if _, err := db.Exec(fmt.Sprintf("CREATE TABLE t%02d (id INTEGER)", index)); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	result := fileSQLiteRun(t, path)
	tables, _ := result.Metrics["sqlite_tables"].([]interface{})
	if len(tables) != 50 || result.Metrics["sqlite_tables_total"] != float64(60) {
		t.Fatalf("tables %d total %v", len(tables), result.Metrics["sqlite_tables_total"])
	}
}

func TestFileSQLiteTerminalShowsFacts(t *testing.T) {
	dir := t.TempDir()
	path := fileSQLiteMake(t, dir, "app.db", false)
	fileTestInspectors(t, fileSQLiteInspector())
	_, output := fileTestTerminal(t, nil, path)
	for _, want := range []string{"users", "orders", "rollback", "UTF-8"} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q in:\n%s", want, output)
		}
	}
}

func TestFileSQLiteShortHeaderWarns(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "short.db", []byte("SQLite format 3\x00"+strings.Repeat("\x00", 20)))
	result := fileSQLiteRun(t, path)
	if _, ok := result.Metrics["sqlite_page_size"]; ok {
		t.Fatalf("header facts from a short header: %+v", result.Metrics)
	}
	if !strings.Contains(strings.Join(result.Warnings, "\n"), "shorter than 100 bytes") {
		t.Fatalf("warnings: %v", result.Warnings)
	}
}

// 테이블을 읽는 동안 경로가 다른 파일로 바뀌면 헤더 사실과 섞어 성공으로 보이지 않는다.
func TestFileSQLiteTablesRefuseAPathSwappedDuringTheRead(t *testing.T) {
	dir := t.TempDir()
	path := fileSQLiteMake(t, dir, "app.db", false)
	other := fileSQLiteMake(t, dir, "other.db", false)
	otherInfo, err := os.Stat(other)
	if err != nil {
		t.Fatal(err)
	}
	src := defaultFileSources()
	real, _ := filepath.EvalSymlinks(path)
	info, _ := os.Lstat(real)
	facts := &fileFacts{Path: real, RealPath: real, Kind: "regular", Info: info, Src: src}
	calls := 0
	src.Stat = func(name string) (os.FileInfo, error) {
		calls++
		return otherInfo, nil
	}
	if _, _, err := fileSQLiteTables(context.Background(), facts); err == nil {
		t.Fatalf("a swapped path must not give a table list (stat calls %d)", calls)
	}
}
