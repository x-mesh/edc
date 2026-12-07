package edc

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	aiHistoryWorkers      = 8
	aiHistoryPrefixMin    = 6
	aiHistoryProbeTurns   = 2
	aiHistoryProbeCalls   = 5
	aiHistoryHiddenAuto   = "automated"
	aiHistoryHiddenProbe  = "probe"
	aiHistorySubagentFrom = "subagent"
)

var (
	errAIHistoryShortPrefix = errors.New("session prefix needs at least 6 characters")
	aiHistoryCodexName      = regexp.MustCompile(`^rollout-.+-([0-9A-Za-z]{8}-[0-9A-Za-z]{4}-[0-9A-Za-z]{4}-[0-9A-Za-z]{4}-[0-9A-Za-z]{12})\.jsonl$`)
)

type aiHistoryFile struct {
	ID      string
	Tool    string
	Path    string
	ModTime time.Time
}

type aiHistoryRow struct {
	ID            string    `json:"id"`
	Tool          string    `json:"tool"`
	Project       string    `json:"project"`
	Cwd           string    `json:"cwd"`
	Last          time.Time `json:"last"`
	Turns         int       `json:"turns"`
	Tools         int       `json:"tools"`
	ParallelShare float64   `json:"parallel_share"`
	WaitMS        int64     `json:"wait_ms"`
	Compactions   int       `json:"compactions"`
	SizeBytes     int64     `json:"size_bytes"`
	File          string    `json:"file"`
	Hidden        string    `json:"hidden,omitempty"`
	Partial       bool      `json:"partial,omitempty"`
	Error         string    `json:"error,omitempty"`
}

type aiHistoryHidden struct {
	Automated int `json:"automated"`
	Probe     int `json:"probe"`
}

// aiHistoryCandidates는 Claude 프로젝트 폴더 바로 아래의 기록과 Codex 세션 트리의 기록을 모은다.
// Claude의 subagents 폴더는 한 단계 더 깊어서 들어가지 않는다. 없는 폴더는 오류가 아니다.
func aiHistoryCandidates(claudeDir, codexDir, tool string) []aiHistoryFile {
	var files []aiHistoryFile
	if tool == "" || tool == "claude" {
		projects, _ := os.ReadDir(filepath.Join(claudeDir, "projects"))
		for _, project := range projects {
			if !project.IsDir() {
				continue
			}
			dir := filepath.Join(claudeDir, "projects", project.Name())
			entries, _ := os.ReadDir(dir)
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || !strings.HasSuffix(name, ".jsonl") {
					continue
				}
				files = append(files, aiHistoryFile{ID: strings.TrimSuffix(name, ".jsonl"), Tool: "claude", Path: filepath.Join(dir, name)})
			}
		}
	}
	if tool == "" || tool == "codex" {
		_ = filepath.WalkDir(filepath.Join(codexDir, "sessions"), func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
				return nil
			}
			id := strings.TrimSuffix(entry.Name(), ".jsonl")
			if match := aiHistoryCodexName.FindStringSubmatch(entry.Name()); match != nil {
				id = match[1]
			}
			files = append(files, aiHistoryFile{ID: id, Tool: "codex", Path: path})
			return nil
		})
	}
	return files
}

// listAIHistoryFiles는 since 이후에 바뀐 기록 파일을 돌려준다. 열어 보지 않고 수정 시각만 본다.
func listAIHistoryFiles(claudeDir, codexDir string, since time.Time, tool string) []aiHistoryFile {
	var files []aiHistoryFile
	for _, file := range aiHistoryCandidates(claudeDir, codexDir, tool) {
		info, err := os.Stat(file.Path)
		if err != nil || info.ModTime().Before(since) {
			continue
		}
		file.ModTime = info.ModTime()
		files = append(files, file)
	}
	return files
}

// findAIHistorySession은 파일 이름의 id가 prefix로 시작하는 기록을 모두 돌려준다. 파일을 열지 않고 기간과 숨김 여부도 보지 않는다.
// 둘 이상이면 호출 쪽이 후보를 보여 주고 고르지 않는다.
func findAIHistorySession(claudeDir, codexDir, prefix string) ([]aiHistoryFile, error) {
	if len([]rune(prefix)) < aiHistoryPrefixMin {
		return nil, errAIHistoryShortPrefix
	}
	var matches []aiHistoryFile
	for _, file := range aiHistoryCandidates(claudeDir, codexDir, "") {
		if !strings.HasPrefix(file.ID, prefix) {
			continue
		}
		if info, err := os.Stat(file.Path); err == nil {
			file.ModTime = info.ModTime()
		}
		matches = append(matches, file)
	}
	return matches, nil
}

func aiHistoryHiddenReason(record aiHistoryRecord, summary aiHistorySummary) string {
	if record.Entrypoint == "sdk-cli" || record.Originator == "codex_exec" {
		return aiHistoryHiddenAuto
	}
	if summary.Turns < aiHistoryProbeTurns && summary.ToolCalls < aiHistoryProbeCalls {
		return aiHistoryHiddenProbe
	}
	return ""
}

// aiHistoryReadRow는 기록 한 파일을 읽어 목록 줄로 만든다. keep이 false이면 목록에 넣지 않는다(Codex 하위 에이전트).
func aiHistoryReadRow(file aiHistoryFile) (row aiHistoryRow, keep bool) {
	record, err := parseAIHistoryRecord(file.Tool, file.Path, true)
	if err != nil {
		return aiHistoryRow{ID: file.ID, Tool: file.Tool, Last: file.ModTime, File: file.Path, Error: err.Error()}, true
	}
	if record.Tool == "codex" && record.ThreadSource == aiHistorySubagentFrom {
		return aiHistoryRow{}, false
	}
	summary, _ := aiHistoryCheck(record, file.Path)
	row = aiHistoryRow{
		ID:            record.ID,
		Tool:          record.Tool,
		Cwd:           record.Cwd,
		Last:          record.Last,
		Turns:         summary.Turns,
		Tools:         summary.ToolCalls,
		ParallelShare: summary.ParallelShare,
		WaitMS:        summary.WaitMS,
		Compactions:   summary.Compactions,
		SizeBytes:     record.Size,
		File:          file.Path,
		Partial:       record.Partial,
		Hidden:        aiHistoryHiddenReason(record, summary),
	}
	if row.ID == "" {
		row.ID = file.ID
	}
	if row.Last.IsZero() {
		row.Last = file.ModTime
	}
	if record.Cwd != "" {
		row.Project = filepath.Base(record.Cwd)
	}
	return row, true
}

// listAIHistoryRows는 기록을 병렬로 읽어 Last가 새로운 순으로 돌려준다.
// project가 있으면 그 이름의 줄만 남기고, 숨김 줄은 all이 아니면 빼고 이유별로 센다.
func listAIHistoryRows(claudeDir, codexDir string, since time.Time, tool, project string, all bool) ([]aiHistoryRow, aiHistoryHidden) {
	files := listAIHistoryFiles(claudeDir, codexDir, since, tool)
	results := make([]*aiHistoryRow, len(files))
	jobs := make(chan int)
	var group sync.WaitGroup
	for range min(aiHistoryWorkers, len(files)) {
		group.Add(1)
		go func() {
			defer group.Done()
			for index := range jobs {
				if row, keep := aiHistoryReadRow(files[index]); keep {
					results[index] = &row
				}
			}
		}()
	}
	for index := range files {
		jobs <- index
	}
	close(jobs)
	group.Wait()

	var rows []aiHistoryRow
	var hidden aiHistoryHidden
	for _, row := range results {
		if row == nil || (project != "" && row.Project != project) {
			continue
		}
		switch row.Hidden {
		case aiHistoryHiddenAuto:
			hidden.Automated++
		case aiHistoryHiddenProbe:
			hidden.Probe++
		}
		if row.Hidden != "" && !all {
			continue
		}
		rows = append(rows, *row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].Last.Equal(rows[j].Last) {
			return rows[i].Last.After(rows[j].Last)
		}
		return rows[i].File < rows[j].File
	})
	return rows, hidden
}
