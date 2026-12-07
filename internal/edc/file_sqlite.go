package edc

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"net/url"
	"os"
	"strings"
)

const (
	// fileSQLiteHeaderBytes는 SQLite 파일 헤더의 길이다.
	fileSQLiteHeaderBytes = 100
	// fileSQLiteMaxTables는 화면과 metrics에 보이는 테이블 이름의 상한이다.
	fileSQLiteMaxTables = 50
)

func init() { registerFileInspector(fileSQLiteInspector()) }

func fileSQLiteInspector() fileInspector {
	return fileInspector{
		Name:    "sqlite",
		Order:   330,
		Applies: func(f *fileFacts) bool { return f.Type == "sqlite" },
		Inspect: fileSQLiteInspect,
	}
}

func fileSQLiteInspect(ctx context.Context, f *fileFacts) fileOutput {
	output := fileOutput{Metrics: map[string]any{}}
	var lines []fileLine
	if len(f.Head) >= fileSQLiteHeaderBytes {
		pageSize := fileSQLitePageSize(f.Head)
		journal := fileSQLiteJournal(f.Head)
		encoding := fileSQLiteEncoding(f.Head)
		output.Metrics["sqlite_page_size"] = pageSize
		output.Metrics["sqlite_journal_mode"] = journal
		output.Metrics["sqlite_encoding"] = encoding
		journalText := T("file.sqlite.journal_unknown")
		switch journal {
		case "wal":
			journalText = T("file.sqlite.journal_wal")
		case "rollback":
			journalText = T("file.sqlite.journal_rollback")
		}
		if encoding == "unknown" {
			encoding = T("file.sqlite.encoding_unknown")
		}
		lines = append(lines,
			fileLine{T("file.sqlite.page_size"), T("file.sqlite.bytes", pageSize)},
			fileLine{T("file.sqlite.journal"), journalText},
			fileLine{T("file.sqlite.encoding"), encoding})
	} else {
		output.Warnings = append(output.Warnings, T("file.sqlite.header_short"))
	}

	if info, err := f.Src.Stat(f.RealPath + "-wal"); err == nil && info.Size() > 0 {
		output.Warnings = append(output.Warnings, T("file.sqlite.wal_pending"))
	}

	names, total, err := fileSQLiteTables(ctx, f)
	if err != nil {
		output.Warnings = append(output.Warnings, T("file.sqlite.tables_unreadable", viewSanitize(err.Error())))
	} else {
		shown := make([]string, len(names))
		for index, name := range names {
			shown[index] = viewSanitize(name)
		}
		output.Metrics["sqlite_tables"] = shown
		output.Metrics["sqlite_tables_total"] = total
		value := T("file.sqlite.tables_none")
		if total > 0 {
			value = T("file.sqlite.tables_shown", strings.Join(shown, ", "), len(shown), total)
			if total == len(shown) {
				value = strings.Join(shown, ", ")
			}
		}
		lines = append(lines, fileLine{T("file.sqlite.tables"), value})
	}
	if len(lines) > 0 {
		output.Sections = []fileSection{{Title: T("file.sqlite.title"), Lines: lines}}
	}
	return output
}

// fileSQLitePageSize는 헤더 16-17바이트다. 1은 65536을 뜻한다.
func fileSQLitePageSize(head []byte) int {
	size := int(binary.BigEndian.Uint16(head[16:18]))
	if size == 1 {
		return 65536
	}
	return size
}

// fileSQLiteJournal은 헤더 18-19바이트(쓰기와 읽기 버전)로 정한다. PRAGMA journal_mode는 연결을 바꿀 수 있어 쓰지 않는다.
func fileSQLiteJournal(head []byte) string {
	switch {
	case head[18] == 2 && head[19] == 2:
		return "wal"
	case head[18] == 1 && head[19] == 1:
		return "rollback"
	}
	return "unknown"
}

func fileSQLiteEncoding(head []byte) string {
	switch binary.BigEndian.Uint32(head[56:60]) {
	case 1:
		return "UTF-8"
	case 2:
		return "UTF-16le"
	case 3:
		return "UTF-16be"
	}
	return "unknown"
}

// fileSQLiteTables는 mode=ro와 immutable=1로 연 연결 하나로 테이블 이름을 읽는다. immutable은 잠금을 잡지 않고 -wal, -shm,
// -journal 파일을 만들지 않으며, 다른 프로그램이 잠근 파일에서도 기다리지 않는다. 대신 아직 checkpoint하지 않은 변경은 보지 못한다.
func fileSQLiteTables(ctx context.Context, f *fileFacts) ([]string, int, error) {
	// 연결하기 전에 일반 파일인지, 열 때까지 바뀌지 않았는지 본다. 읽는 동안 이 핸들을 쥐고 있다가 끝난 뒤 경로가 같은 파일을
	// 가리키는지 다시 보므로, 헤더 사실과 다른 파일의 테이블 목록이 섞이지 않는다.
	guard, err := fileOpenRegular(f)
	if err != nil {
		return nil, 0, err
	}
	defer guard.Close()
	guardInfo, err := guard.Stat()
	if err != nil {
		return nil, 0, err
	}

	uri := url.URL{Scheme: "file", Path: f.RealPath, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	// 개수와 이름을 한 문장으로 읽는다. 따로 읽으면 그 사이에 스키마가 바뀐 파일에서 둘이 맞지 않는다.
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT name, count(*) OVER () FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%%' ORDER BY name LIMIT %d", fileSQLiteMaxTables))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var names []string
	total := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name, &total); err != nil {
			return nil, 0, err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	current, err := f.Src.Stat(f.RealPath)
	if err != nil {
		return nil, 0, err
	}
	if !os.SameFile(guardInfo, current) {
		return nil, 0, errFileChanged
	}
	return names, total, nil
}
