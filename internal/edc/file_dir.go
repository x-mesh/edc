package edc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// fileDirBatch는 ReadDir 한 번에 받는 항목 수다. 항목이 수십만 개인 디렉터리도 한꺼번에 메모리에 올리지 않는다.
	fileDirBatch = 1000
	// fileDirFindingTypes는 여러 경로 화면의 한 줄에 쓰는 형식 수다.
	fileDirFindingTypes = 3
)

// fileDirEntryLimit는 한 디렉터리에서 읽는 항목 수의 상한이다. 테스트가 낮춘다.
var fileDirEntryLimit = 10000

// fileDirType은 앞부분으로 고른 형식 하나의 개수와 크기 합이다.
type fileDirType struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
	Bytes int64  `json:"bytes"`
}

// fileDirScan은 직접 자식만 센 결과다. 하위 디렉터리로 내려가지 않는다.
type fileDirScan struct {
	entries    int
	complete   bool
	byType     map[string]*fileDirType
	kinds      map[string]int
	mismatches int
	unreadable int
}

// fileDirSummarize는 디렉터리의 직접 자식을 형식별로 센다. 일반 파일은 앞부분만 읽고, 다른 종류는 열지 않고 종류로만 센다.
// symlink는 따라가지 않는다. 전체 읽기, hash, process와 패키지 조회는 하지 않는다.
func fileDirSummarize(ctx context.Context, f *fileFacts, result *Result, entry *fileEntry) {
	root := f.RealPath
	if root == "" {
		root = f.Path
	}
	directory, err := f.Src.Open(root, os.O_RDONLY, 0)
	if err != nil {
		message := T("file.dir.error", err)
		result.Error = &DiagnosticError{Kind: "readdir", Message: message}
		return
	}
	defer directory.Close()
	scan := &fileDirScan{byType: map[string]*fileDirType{}, kinds: map[string]int{}}
	stopped, readErr := fileDirRead(ctx, directory, root, f, scan)
	switch {
	case readErr != nil && scan.entries == 0:
		result.Error = &DiagnosticError{Kind: "readdir", Message: T("file.dir.error", readErr)}
		return
	case readErr != nil:
		result.Warnings = append(result.Warnings, T("file.dir.warning.readdir", scan.entries, readErr))
	case stopped:
		result.Warnings = append(result.Warnings, T("file.dir.warning.stopped", scan.entries))
	}
	scan.complete = scan.complete && !stopped && readErr == nil
	types := fileDirSortedTypes(scan.byType)
	result.Metrics["directory"] = map[string]interface{}{
		"entries": scan.entries, "complete": scan.complete, "by_type": types, "mismatches": scan.mismatches,
		"kinds": scan.kinds, "unreadable": scan.unreadable,
	}
	fileDirAddNext(result, f.Path)
	entry.sections = append(entry.sections, fileDirSection(scan, types))
	summary := T("file.dir.summary", scan.entries)
	if !scan.complete && !stopped && readErr == nil {
		summary = T("file.dir.summary_first", scan.entries)
	}
	entry.dirSummary = summary
	entry.dirFinding = fileDirFinding(types)
}

// fileDirReader는 fileDirRead가 쓰는 디렉터리 읽기다. 테스트가 읽기 오류를 만든다.
type fileDirReader interface {
	ReadDir(n int) ([]os.DirEntry, error)
}

// fileDirRead는 항목을 batch로 읽어 scan에 센다. 상한을 채운 뒤 항목이 더 있는지 하나를 더 읽어 complete를 정한다.
func fileDirRead(ctx context.Context, directory fileDirReader, root string, f *fileFacts, scan *fileDirScan) (stopped bool, err error) {
	for scan.entries < fileDirEntryLimit {
		if ctx.Err() != nil {
			return true, nil
		}
		entries, readErr := directory.ReadDir(min(fileDirBatch, fileDirEntryLimit-scan.entries))
		for _, item := range entries {
			if ctx.Err() != nil {
				return true, nil
			}
			fileDirCount(ctx, filepath.Join(root, item.Name()), item.Name(), f, scan)
		}
		if errors.Is(readErr, io.EOF) {
			scan.complete = true
			return false, nil
		}
		if readErr != nil {
			return false, readErr
		}
	}
	more, readErr := directory.ReadDir(1)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return false, readErr
	}
	scan.complete = len(more) == 0
	return false, nil
}

// fileDirCount는 자식 하나를 센다. 일반 파일만 열고, 그것도 앞부분만 읽는다.
func fileDirCount(ctx context.Context, path, name string, f *fileFacts, scan *fileDirScan) {
	scan.entries++
	info, err := f.Src.Lstat(path)
	if err != nil {
		scan.kinds["other"]++
		return
	}
	kind := fileKind(info.Mode())
	if kind != "regular" {
		scan.kinds[kind]++
		return
	}
	child := &fileFacts{Path: path, RealPath: path, Info: info, Kind: kind, Src: f.Src}
	head, err := fileReadHead(child)
	if err != nil {
		scan.unreadable++
		return
	}
	detected, _, _ := fileDetectType(head)
	row := scan.byType[detected]
	if row == nil {
		row = &fileDirType{Type: detected}
		scan.byType[detected] = row
	}
	row.Count++
	row.Bytes += info.Size()
	if fileExtensionMismatch(strings.ToLower(filepath.Ext(name)), detected) {
		scan.mismatches++
	}
}

func fileDirSortedTypes(byType map[string]*fileDirType) []fileDirType {
	types := make([]fileDirType, 0, len(byType))
	for _, row := range byType {
		types = append(types, *row)
	}
	sort.Slice(types, func(i, j int) bool {
		if types[i].Count != types[j].Count {
			return types[i].Count > types[j].Count
		}
		return types[i].Type < types[j].Type
	})
	return types
}

// fileDirAddNext는 다음 명령 "edc du <path>"를 더한다. 검사기가 이미 둔 명령은 그대로 두고 뒤에 잇는다.
func fileDirAddNext(result *Result, path string) {
	command := "edc du " + quoteLocalShellWord(path)
	next, _ := result.Metrics["next"].([]string)
	result.Metrics["next"] = append(next, command)
	if result.Next == "" {
		result.Next = command
	}
}

func fileDirSection(scan *fileDirScan, types []fileDirType) fileSection {
	section := fileSection{Title: T("file.dir.title")}
	add := func(label, value string) { section.Lines = append(section.Lines, fileLine{Label: label, Value: value}) }
	add(T("file.dir.entries"), fmt.Sprint(scan.entries))
	for _, row := range types {
		add(row.Type, T("file.dir.type_value", row.Count, formatCtrBytes(uint64(row.Bytes))))
	}
	if len(scan.kinds) > 0 {
		names := make([]string, 0, len(scan.kinds))
		for kind := range scan.kinds {
			names = append(names, kind)
		}
		sort.Strings(names)
		parts := make([]string, len(names))
		for index, kind := range names {
			parts[index] = fmt.Sprintf("%s %d", T("file.kind."+kind), scan.kinds[kind])
		}
		add(T("file.dir.kinds"), strings.Join(parts, ", "))
	}
	add(T("file.dir.mismatches"), fmt.Sprint(scan.mismatches))
	if scan.unreadable > 0 {
		add(T("file.dir.unreadable"), fmt.Sprint(scan.unreadable))
	}
	return section
}

// fileDirFinding은 여러 경로 화면의 한 줄에 쓰는 형식별 개수다.
func fileDirFinding(types []fileDirType) string {
	parts := make([]string, 0, fileDirFindingTypes)
	for _, row := range types[:min(len(types), fileDirFindingTypes)] {
		parts = append(parts, fmt.Sprintf("%s %d", row.Type, row.Count))
	}
	return strings.Join(parts, ", ")
}
