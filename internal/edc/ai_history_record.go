package edc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
)

// aiHistoryRecord는 끝난 세션 기록 하나를 턴, 단계, 도구 호출로 풀어 낸 것이다.
// 도구 입력과 출력 전체는 남기지 않고 aiHookClip으로 줄인 글자와 숫자만 남긴다.
type aiHistoryRecord struct {
	ID           string
	Tool         string
	Cwd          string
	Entrypoint   string
	Originator   string
	ThreadSource string
	Started      time.Time
	Last         time.Time
	Size         int64
	Lines        int
	Partial      bool
	DenialsKnown bool
	Preamble     aiHistoryTurn
	Turns        []aiHistoryTurn
	Compactions  []aiHistoryMark
	Unknown      int
}

type aiHistoryMark struct {
	Line    int
	At      time.Time
	Trigger string
}

// aiHistoryTurn은 입력한 프롬프트 하나와 그 뒤의 단계다. 첫 프롬프트 앞의 줄은 Index 0인 Preamble에 모으고 Turns에 세지 않는다.
type aiHistoryTurn struct {
	Index         int
	Line          int
	At            time.Time
	Prompt        string
	Steps         []aiHistoryStep
	InnerFailures []aiHistoryInnerFailure
}

// aiHistoryInnerFailure는 REPL 스크립트 안에서 실패한 호출이다. REPL 호출과 이어지지 않아 턴에만 남긴다.
type aiHistoryInnerFailure struct {
	Line  int
	At    time.Time
	Error string
}

type aiHistoryStep struct {
	Index int
	Line  int
	At    time.Time
	Calls []aiHistoryCall
}

type aiHistoryCall struct {
	Line       int
	Tool       string
	Detail     string
	Started    time.Time
	Ended      time.Time
	Done       bool
	Failed     bool
	Error      string
	Denied     bool
	Background bool
	REPL       bool
	Inner      int
}

// aiHistoryCutError는 기록이 줄 중간에서 끝났다는 오류다. Offset은 잘린 줄이 시작한 바이트 위치다.
type aiHistoryCutError struct {
	Path   string
	Offset int64
}

func (err *aiHistoryCutError) Error() string {
	return fmt.Sprintf("%s ends inside a line that starts at byte %d", err.Path, err.Offset)
}

type aiHistoryLoc struct{ turn, step, call int }

type aiHistoryBuilder struct {
	record  aiHistoryRecord
	turns   []*aiHistoryTurn
	calls   map[string]aiHistoryLoc
	steps   map[string]int
	repl    *aiHistoryLoc
	open    int
	started bool
}

func (builder *aiHistoryBuilder) current() int { return len(builder.turns) - 1 }

func (builder *aiHistoryBuilder) startTurn(line int, at time.Time, prompt string) {
	builder.turns = append(builder.turns, &aiHistoryTurn{Index: len(builder.turns), Line: line, At: at, Prompt: prompt})
	builder.steps = map[string]int{}
	builder.open = -1
}

func (builder *aiHistoryBuilder) addStep(line int, at time.Time) int {
	turn := builder.turns[builder.current()]
	turn.Steps = append(turn.Steps, aiHistoryStep{Index: len(turn.Steps) + 1, Line: line, At: at})
	return len(turn.Steps) - 1
}

func (builder *aiHistoryBuilder) addCall(step int, call aiHistoryCall, id string) aiHistoryLoc {
	turn := builder.turns[builder.current()]
	turn.Steps[step].Calls = append(turn.Steps[step].Calls, call)
	loc := aiHistoryLoc{builder.current(), step, len(turn.Steps[step].Calls) - 1}
	if id != "" {
		builder.calls[id] = loc
	}
	return loc
}

func (builder *aiHistoryBuilder) call(loc aiHistoryLoc) *aiHistoryCall {
	return &builder.turns[loc.turn].Steps[loc.step].Calls[loc.call]
}

// finish는 결과가 온 호출을 닫는다. 끝 시각이 시작보다 앞서면 시작과 같게 둔다.
func (builder *aiHistoryBuilder) finish(id string, at time.Time) (*aiHistoryCall, bool) {
	loc, ok := builder.calls[id]
	if !ok {
		return nil, false
	}
	call := builder.call(loc)
	call.Done, call.Ended = true, at
	if at.Before(call.Started) {
		call.Ended = call.Started
	}
	return call, true
}

// aiHistoryMaxLine은 기록 한 줄의 상한이다. 도구 결과 한 건이 아주 크면 그 줄을 읽느라 메모리를 다 쓸 수 있다.
var aiHistoryMaxLine = 64 << 20

// parseAIHistoryRecord는 세션 기록 한 파일을 처음부터 끝까지 읽는다. aiHistoryMaxLine보다 긴 줄이 있으면 오류를 돌려준다.
// 마지막 줄이 줄바꿈 없이 JSON이 아니면 기록이 쓰는 중에 끊긴 것이다. partial이 아니면 오류를 돌려주고, partial이면 그 줄을 버린다.
func parseAIHistoryRecord(tool, path string, partial bool) (aiHistoryRecord, error) {
	if tool != "claude" && tool != "codex" {
		return aiHistoryRecord{}, fmt.Errorf("unknown tool %q", tool)
	}
	file, err := os.Open(path)
	if err != nil {
		return aiHistoryRecord{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return aiHistoryRecord{}, err
	}
	builder := &aiHistoryBuilder{calls: map[string]aiHistoryLoc{}, open: -1}
	builder.record = aiHistoryRecord{Tool: tool, Size: info.Size(), DenialsKnown: tool == "claude"}
	builder.startTurn(0, time.Time{}, "")

	reader := bufio.NewReaderSize(file, 256<<10)
	var offset int64
	for {
		line, readErr := aiHistoryReadLine(reader)
		if errors.Is(readErr, errAIHistoryLongLine) {
			return aiHistoryRecord{}, fmt.Errorf("%s: line %d: %w", path, builder.record.Lines+1, readErr)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return aiHistoryRecord{}, readErr
		}
		if len(line) > 0 {
			terminated := line[len(line)-1] == '\n'
			body := strings.TrimSpace(string(line))
			if !terminated && !json.Valid([]byte(body)) {
				if !partial {
					return aiHistoryRecord{}, &aiHistoryCutError{Path: path, Offset: offset}
				}
				builder.record.Partial = true
			} else if body != "" {
				builder.record.Lines++
				builder.add(tool, builder.record.Lines, []byte(body))
			}
			offset += int64(len(line))
		}
		if readErr != nil {
			break
		}
	}
	return builder.result(), nil
}

// aiHistoryRecordText replaces every control character in text from a record, escape included, so a record cannot
// paint its own colours or move the cursor when edc prints it. Newlines and tabs become spaces.
func aiHistoryRecordText(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return '\uFFFD'
		}
		return r
	}, text)
}

var errAIHistoryLongLine = errors.New("line longer than the limit")

// aiHistoryReadLine reads one line like ReadBytes('\n') but stops at aiHistoryMaxLine.
func aiHistoryReadLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		if len(line)+len(chunk) > aiHistoryMaxLine {
			return nil, fmt.Errorf("%w (%d MiB)", errAIHistoryLongLine, aiHistoryMaxLine>>20)
		}
		line = append(line, chunk...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func (builder *aiHistoryBuilder) result() aiHistoryRecord {
	record := builder.record
	record.Preamble = *builder.turns[0]
	for _, turn := range builder.turns[1:] {
		record.Turns = append(record.Turns, *turn)
	}
	record.clean()
	return record
}

// clean passes every string that came from the record through aiHistoryRecordText. Every view prints the record
// through here, so the colour codes that reach the terminal are the ones that edc paints.
func (record *aiHistoryRecord) clean() {
	for _, text := range []*string{&record.ID, &record.Cwd, &record.Entrypoint, &record.Originator, &record.ThreadSource} {
		*text = aiHistoryRecordText(*text)
	}
	for index := range record.Compactions {
		record.Compactions[index].Trigger = aiHistoryRecordText(record.Compactions[index].Trigger)
	}
	turns := append([]*aiHistoryTurn{&record.Preamble}, make([]*aiHistoryTurn, 0, len(record.Turns))...)
	for index := range record.Turns {
		turns = append(turns, &record.Turns[index])
	}
	for _, turn := range turns {
		turn.Prompt = aiHistoryRecordText(turn.Prompt)
		for index := range turn.InnerFailures {
			turn.InnerFailures[index].Error = aiHistoryRecordText(turn.InnerFailures[index].Error)
		}
		for _, step := range turn.Steps {
			for index := range step.Calls {
				call := &step.Calls[index]
				call.Tool, call.Detail, call.Error = aiHistoryRecordText(call.Tool), aiHistoryRecordText(call.Detail), aiHistoryRecordText(call.Error)
			}
		}
	}
}

func (builder *aiHistoryBuilder) seen(at time.Time) {
	if at.IsZero() {
		return
	}
	if builder.record.Started.IsZero() || at.Before(builder.record.Started) {
		builder.record.Started = at
	}
	if at.After(builder.record.Last) {
		builder.record.Last = at
	}
}

func aiHistoryTime(text string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}
	}
	return at
}

func (builder *aiHistoryBuilder) add(tool string, number int, line []byte) {
	if line[0] != '{' {
		builder.record.Unknown++
		return
	}
	if tool == "claude" {
		builder.addClaude(number, line)
	} else {
		builder.addCodex(number, line)
	}
}

type aiHistoryClaudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

type aiHistoryClaudeLine struct {
	Type               string `json:"type"`
	Subtype            string `json:"subtype"`
	IsMeta             bool   `json:"isMeta"`
	IsVirtual          bool   `json:"isVirtual"`
	IsCompactSummary   bool   `json:"isCompactSummary"`
	Timestamp          string `json:"timestamp"`
	SessionID          string `json:"sessionId"`
	Cwd                string `json:"cwd"`
	Entrypoint         string `json:"entrypoint"`
	PermissionDecision struct {
		Decision string `json:"decision"`
	} `json:"permissionDecision"`
	CompactMetadata struct {
		Trigger string `json:"trigger"`
	} `json:"compactMetadata"`
	Message struct {
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// aiHistoryDecode는 JSON 객체가 아닌 줄만 오류로 본다. 필드 타입이 달라도 읽은 만큼은 쓴다.
func aiHistoryDecode(line []byte, into any) bool {
	err := json.Unmarshal(line, into)
	var mismatch *json.UnmarshalTypeError
	return err == nil || errors.As(err, &mismatch)
}

func aiHistoryBlocks(raw json.RawMessage) (text string, blocks []aiHistoryClaudeBlock, isString bool) {
	if json.Unmarshal(raw, &text) == nil {
		return text, nil, true
	}
	_ = json.Unmarshal(raw, &blocks)
	return "", blocks, false
}

func (builder *aiHistoryBuilder) addClaude(number int, line []byte) {
	var entry aiHistoryClaudeLine
	if !aiHistoryDecode(line, &entry) {
		builder.record.Unknown++
		return
	}
	at := aiHistoryTime(entry.Timestamp)
	builder.seen(at)
	record := &builder.record
	if record.ID == "" {
		record.ID = entry.SessionID
	}
	if record.Cwd == "" {
		record.Cwd = entry.Cwd
	}
	if record.Entrypoint == "" {
		record.Entrypoint = entry.Entrypoint
	}
	switch entry.Type {
	case "system":
		if entry.Subtype == "compact_boundary" {
			record.Compactions = append(record.Compactions, aiHistoryMark{Line: number, At: at, Trigger: entry.CompactMetadata.Trigger})
		}
	case "assistant":
		builder.addClaudeAssistant(number, at, entry)
	case "user":
		builder.addClaudeUser(number, at, line, entry)
	}
}

func (builder *aiHistoryBuilder) addClaudeAssistant(number int, at time.Time, entry aiHistoryClaudeLine) {
	_, blocks, _ := aiHistoryBlocks(entry.Message.Content)
	if entry.IsVirtual {
		for _, block := range blocks {
			if block.Type == "tool_use" && builder.repl != nil {
				builder.call(*builder.repl).Inner++
			}
		}
		return
	}
	step, found := builder.steps[entry.Message.ID]
	if entry.Message.ID == "" || !found {
		step = builder.addStep(number, at)
		if entry.Message.ID != "" {
			builder.steps[entry.Message.ID] = step
		}
	}
	for _, block := range blocks {
		if block.Type != "tool_use" {
			continue
		}
		var input struct {
			Background bool `json:"run_in_background"`
		}
		_ = json.Unmarshal(block.Input, &input)
		loc := builder.addCall(step, aiHistoryCall{
			Line:       number,
			Tool:       block.Name,
			Detail:     aiHookToolDetail(block.Name, block.Input),
			Started:    at,
			Background: input.Background,
			REPL:       block.Name == "REPL",
		}, block.ID)
		if block.Name == "REPL" {
			builder.repl = &loc
		}
	}
}

func (builder *aiHistoryBuilder) addClaudeUser(number int, at time.Time, line []byte, entry aiHistoryClaudeLine) {
	text, blocks, isString := aiHistoryBlocks(entry.Message.Content)
	hasResult := false
	for _, block := range blocks {
		hasResult = hasResult || block.Type == "tool_result"
	}
	if hasResult {
		for _, block := range blocks {
			if block.Type != "tool_result" {
				continue
			}
			failure := ""
			if block.IsError {
				failure = aiHookClip(aiClaudeResultText(block.Content), false)
			}
			if entry.IsVirtual {
				if block.IsError {
					turn := builder.turns[builder.current()]
					turn.InnerFailures = append(turn.InnerFailures, aiHistoryInnerFailure{Line: number, At: at, Error: failure})
				}
				continue
			}
			call, ok := builder.finish(block.ToolUseID, at)
			if !ok {
				continue
			}
			call.Failed, call.Error = block.IsError, failure
			call.Denied = entry.PermissionDecision.Decision == "reject"
		}
		return
	}
	if entry.IsMeta || entry.IsVirtual || entry.IsCompactSummary {
		return
	}
	if !isString {
		var parts []string
		for _, block := range blocks {
			if block.Type == "text" {
				parts = append(parts, block.Text)
			}
		}
		text = strings.Join(parts, " ")
	}
	if strings.Contains(text, "<task-notification>") && len(aiNotifications(line)) > 0 {
		return
	}
	builder.startTurn(number, at, aiHookClip(aiPromptText(text), false))
}

type aiHistoryCodexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type aiHistoryCodexPayload struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	Cwd          string          `json:"cwd"`
	Originator   string          `json:"originator"`
	ThreadSource string          `json:"thread_source"`
	Message      string          `json:"message"`
	Name         string          `json:"name"`
	Input        string          `json:"input"`
	Arguments    string          `json:"arguments"`
	CallID       string          `json:"call_id"`
	Output       json.RawMessage `json:"output"`
}

func (builder *aiHistoryBuilder) addCodex(number int, line []byte) {
	var entry aiHistoryCodexLine
	if !aiHistoryDecode(line, &entry) {
		builder.record.Unknown++
		return
	}
	at := aiHistoryTime(entry.Timestamp)
	builder.seen(at)
	var payload aiHistoryCodexPayload
	_ = json.Unmarshal(entry.Payload, &payload)
	record := &builder.record
	switch entry.Type {
	case "session_meta":
		record.ID, record.Cwd = payload.ID, payload.Cwd
		record.Originator, record.ThreadSource = payload.Originator, payload.ThreadSource
	case "compacted":
		record.Compactions = append(record.Compactions, aiHistoryMark{Line: number, At: at})
	case "event_msg":
		switch payload.Type {
		case "task_started":
			builder.startTurn(number, at, "")
		case "user_message":
			if turn := builder.turns[builder.current()]; turn.Prompt == "" {
				turn.Prompt = aiHookClip(payload.Message, false)
			}
		}
	case "response_item":
		switch payload.Type {
		case "custom_tool_call", "function_call":
			input := payload.Input
			if payload.Type == "function_call" {
				input = payload.Arguments
			}
			if builder.open < 0 {
				builder.open = builder.addStep(number, at)
			}
			builder.addCall(builder.open, aiHistoryCall{
				Line:    number,
				Tool:    payload.Name,
				Detail:  aiCodexToolDetail(payload.Name, input),
				Started: at,
			}, payload.CallID)
		case "custom_tool_call_output", "function_call_output":
			call, ok := builder.finish(payload.CallID, at)
			if !ok {
				return
			}
			builder.open = -1
			if failure, failed := aiCodexFailure(payload.Output); failed {
				call.Failed, call.Error = true, failure
			}
		}
	}
}
