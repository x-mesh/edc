package edc

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
)

type grepPathRoot struct {
	path      string
	directory bool
}

func grepPathRoots(paths []string) []grepPathRoot {
	roots := make([]grepPathRoot, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		roots = append(roots, grepPathRoot{path: path, directory: err == nil && info.IsDir()})
	}
	return roots
}

// grepCodeScan은 코드 검색 대상과, 제외 규칙이나 숨김 규칙으로 뺀 항목 수다. 뺀 디렉터리는 안을 읽지 않으므로 하나로 센다.
type grepCodeScan struct {
	files, problems []string
	directories     int
	ignored, hidden int
}

func grepCodeTargets(paths []string, options grepOptions) ([]string, int, []string) {
	scan := grepCodeScanPaths(paths, options)
	return scan.files, scan.directories, scan.problems
}

func grepCodeScanPaths(paths []string, options grepOptions) grepCodeScan {
	var scan grepCodeScan
	for _, root := range paths {
		info, err := os.Stat(root)
		if err != nil {
			scan.problems = append(scan.problems, err.Error())
			continue
		}
		if !info.IsDir() {
			scan.files = append(scan.files, root)
			continue
		}
		scan.directories++
		// 하위 경로는 filepath.Join으로 정리된 형태가 된다. 루트도 정리해야 "src/"와 "src"가 같은 결과를 낸다.
		root = filepath.Clean(root)
		absolute, err := filepath.Abs(root)
		if err != nil {
			scan.problems = append(scan.problems, err.Error())
			continue
		}
		base := absolute
		for current := absolute; ; current = filepath.Dir(current) {
			if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
				base = current
				break
			}
			parent := filepath.Dir(current)
			if parent == current {
				break
			}
		}
		var patterns []gitignore.Pattern
		ancestors := []string{}
		for d := absolute; d != base; d = filepath.Dir(d) {
			ancestors = append(ancestors, d)
		}
		ancestors = append(ancestors, base)
		for i := len(ancestors) - 1; i >= 1 && !options.noIgnore; i-- {
			if err := grepReadIgnore(ancestors[i], grepIgnoreDomain(base, ancestors[i]), &patterns); err != nil {
				scan.problems = append(scan.problems, err.Error())
			}
		}
		domain := grepIgnoreDomain(base, absolute)
		// 이름으로 준 디렉터리는 제외 규칙보다 앞선다. 상위 규칙이 이 디렉터리를 빼면 그 규칙을 버리고, 안의 .gitignore만 쓴다.
		if len(domain) > 0 && len(patterns) > 0 && gitignore.NewMatcher(patterns).Match(domain, true) {
			domain, patterns = nil, nil
		}
		walk := grepCodeWalk{options: options, spawn: make(chan struct{}, runtime.GOMAXPROCS(0)*grepCodeWalkSpawnPerCPU)}
		result := walk.dir(root, domain, patterns)
		scan.files, scan.problems = append(scan.files, result.files...), append(scan.problems, result.problems...)
		scan.ignored += result.ignored
		scan.hidden += result.hidden
	}
	return scan
}

// grepCodeWalk는 코드 검색 대상을 이름 순서로 모은다. filepath.WalkDir 대신 디렉터리를 직접 읽어, 목록에 .gitignore가
// 있을 때만 연다. 디렉터리마다 없는 .gitignore를 열어 보는 시스템 호출이 큰 저장소 탐색 시간의 절반을 넘었다.
// 디렉터리를 여는 시스템 호출도 하나에 수십 µs라서 하위 디렉터리는 병렬로 읽고, 결과는 이름 순서대로 잇는다.
type grepCodeWalk struct {
	options grepOptions
	// spawn은 하위 디렉터리를 읽으려고 띄우는 goroutine 수의 상한이다. 자리가 없으면 지금 goroutine에서 바로 읽는다. 상위
	// goroutine은 하위 결과를 기다리는 동안 살아 있으므로, 디렉터리마다 띄우면 큰 트리에서 디렉터리 수만큼 goroutine이 쌓인다.
	spawn chan struct{}
}

// grepCodeWalkSpawnPerCPU는 CPU 하나에 둘 탐색 goroutine 수다. 상위 goroutine이 하위 결과를 기다리며 자리를 쥐고 있어도
// 디렉터리를 읽는 goroutine이 CPU 수보다 넉넉하도록 몇 배로 둔다.
const grepCodeWalkSpawnPerCPU = 4

// grepCodeReadEntries는 stop을 볼 때 디렉터리에서 한 번에 읽는 항목 수다.
const grepCodeReadEntries = 1024

type grepCodeWalkResult struct {
	files, problems []string
	ignored, hidden int
}

// grepReadDir는 os.ReadDir처럼 이름 순서로 읽되, stop이 켜지면 남은 항목을 읽지 않고 빈 목록을 돌려준다. 항목이 수십만 개인
// 디렉터리는 목록을 읽는 데만 몇 초가 걸린다.
func grepReadDir(path string, stop func() bool) ([]os.DirEntry, error) {
	if stop == nil {
		return os.ReadDir(path)
	}
	directory, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	var entries []os.DirEntry
	for {
		part, err := directory.ReadDir(grepCodeReadEntries)
		entries = append(entries, part...)
		if err != nil {
			slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
			if err == io.EOF {
				err = nil
			}
			return entries, err
		}
		if stop() {
			return nil, nil
		}
	}
}

// dir는 path 아래를 훑는다. parts는 제외 규칙의 기준에서 본 경로 조각이다.
func (walk *grepCodeWalk) dir(path string, parts []string, patterns []gitignore.Pattern) grepCodeWalkResult {
	var result grepCodeWalkResult
	if walk.options.stop != nil && walk.options.stop() {
		return result
	}
	entries, err := grepReadDir(path, walk.options.stop)
	if err != nil {
		result.problems = append(result.problems, fmt.Sprintf("%s: %v", path, err))
	}
	if !walk.options.noIgnore {
		for _, entry := range entries {
			if entry.Name() == ".gitignore" {
				// 형제 디렉터리가 같은 배열에 덧붙이지 않도록 용량을 잘라 둔다.
				patterns = slices.Clip(patterns)
				if err := grepReadIgnore(path, parts, &patterns); err != nil {
					result.problems = append(result.problems, err.Error())
				}
				break
			}
		}
	}
	matcher := gitignore.NewMatcher(patterns)
	// items는 파일 경로이거나, 아직 읽고 있는 하위 디렉터리의 결과다. 이름 순서를 지키려고 섞어서 둔다.
	type item struct {
		file  string
		child *grepCodeWalkResult
	}
	var items []item
	var group sync.WaitGroup
	for _, entry := range entries {
		if walk.options.stop != nil && walk.options.stop() {
			break
		}
		name := entry.Name()
		if name == ".git" {
			continue
		}
		if !walk.options.hidden && strings.HasPrefix(name, ".") {
			result.hidden++
			continue
		}
		childParts := append(slices.Clip(parts), name)
		if !walk.options.noIgnore && matcher.Match(childParts, entry.IsDir()) {
			result.ignored++
			continue
		}
		child := filepath.Join(path, name)
		if entry.IsDir() {
			pending := &grepCodeWalkResult{}
			items = append(items, item{child: pending})
			select {
			case walk.spawn <- struct{}{}:
				group.Go(func() {
					defer func() { <-walk.spawn }()
					*pending = walk.dir(child, childParts, patterns)
				})
			default:
				*pending = walk.dir(child, childParts, patterns)
			}
			continue
		}
		if entry.Type().IsRegular() {
			items = append(items, item{file: child})
		}
	}
	group.Wait()
	for _, item := range items {
		if item.child == nil {
			result.files = append(result.files, item.file)
			continue
		}
		result.files = append(result.files, item.child.files...)
		result.problems = append(result.problems, item.child.problems...)
		result.ignored += item.child.ignored
		result.hidden += item.child.hidden
	}
	return result
}

// grepIgnoreDomain은 저장소 루트 base에서 본 dir의 경로 조각이다. .gitignore 규칙은 이 조각에 상대적으로 맞춘다.
func grepIgnoreDomain(base, dir string) []string {
	relative, err := filepath.Rel(base, dir)
	if err != nil || relative == "." {
		return nil
	}
	return strings.Split(filepath.ToSlash(relative), "/")
}

func grepReadIgnore(dir string, domain []string, patterns *[]gitignore.Pattern) error {
	lines, err := grepIgnoreLines(dir)
	for _, line := range lines {
		*patterns = append(*patterns, gitignore.ParsePattern(line, domain))
	}
	return err
}

// grepIgnoreLines는 dir/.gitignore의 규칙 줄이다. 빈 줄과 주석은 뺀다.
func grepIgnoreLines(dir string) ([]string, error) {
	path := filepath.Join(dir, ".gitignore")
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer f.Close()
	var lines []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return lines, nil
}
