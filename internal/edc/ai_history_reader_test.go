package edc

import (
	"encoding/json"
	"reflect"
	"testing"
)

// 빠른 해석이 받아들인 줄은 encoding/json으로 읽은 값과 같아야 한다. 타입이 다르거나 깨진 줄은 거절해 encoding/json이 판정하게 한다.
func TestAIHistoryReadersMatchEncodingJSON(t *testing.T) {
	claude := []struct {
		line string
		fast bool
	}{
		{claudeUse("2026-12-01T00:00:00Z", "m1", "t1", "Bash", `{"command":"echo \"hi\" \\","run_in_background":true}`), true},
		{claudeResult("2026-12-01T00:00:01Z", "t1", true, `"permissionDecision":{"decision":"reject","source":"user"},`), true},
		{claudePrompt("2026-12-01T00:00:02Z", `"한글 \uac00 \n \"quoted\""`), true},
		{claudePrompt("2026-12-01T00:00:03Z", `[{"type":"text","text":"a \u001b b"},{"type":"image","source":{"data":"x"}}]`), true},
		{`{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","preTokens":1.5e3},"isMeta":false}`, true},
		{` { "type" : null , "isVirtual" : true, "message" : null, "isCompactSummary":true, "compactMetadata":null } `, true},
		{`{"type":"user","message":{"content":null},"message":{"id":"later"}}`, true},
		{`{"t` + aiJSONEscape('y') + `pe":"user","cwd":"/w\\x","entrypoint":"cli"}`, true},
		{`{"type":"user","isMeta":"yes","cwd":"/w"}`, false},
		{`{"type":5,"cwd":"/w"}`, false},
		{`{"type":"user","message":"text"}`, false},
		{`{"type":"user","timestamp":"2026`, false},
		{`{"type":"user"} trailing`, false},
	}
	for _, test := range claude {
		got, ok := readAIHistoryClaudeLine([]byte(test.line))
		if ok != test.fast {
			t.Errorf("%s: fast = %v, want %v", test.line, ok, test.fast)
		}
		var want aiHistoryClaudeLine
		err := json.Unmarshal([]byte(test.line), &want)
		if ok && (err != nil || !reflect.DeepEqual(got, want)) {
			t.Errorf("%s\n got %+v\nwant %+v, %v", test.line, got, want, err)
		}
		var blocks []aiHistoryClaudeBlock
		fast, ok := readAIHistoryClaudeBlocks(want.Message.Content)
		if err := json.Unmarshal(want.Message.Content, &blocks); ok && (err != nil || !reflect.DeepEqual(fast, blocks)) {
			t.Errorf("%s blocks\n got %+v\nwant %+v, %v", test.line, fast, blocks, err)
		}
	}
	for _, line := range []string{
		codexLine("2026-12-01T00:00:00Z", "session_meta", `{"id":"c1","cwd":"/w","originator":"codex_exec","thread_source":"subagent","git":{"branch":"x"}}`),
		codexLine("2026-12-01T00:00:01Z", "response_item", `{"type":"function_call","name":"exec","arguments":"{\"cmd\":\"ls\"}","call_id":"x"}`),
		codexLine("2026-12-01T00:00:02Z", "response_item", `{"type":"custom_tool_call_output","call_id":"x","output":[{"type":"input_text","text":"{\"exit_code\":2}"}]}`),
		codexLine("2026-12-01T00:00:03Z", "event_msg", `{"type":"user_message","message":"a\nb"}`),
	} {
		var want aiHistoryCodexLine
		var wantPayload aiHistoryCodexPayload
		if err := json.Unmarshal([]byte(line), &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(want.Payload, &wantPayload); err != nil {
			t.Fatal(err)
		}
		got, ok := readAIHistoryCodexLine([]byte(line))
		payload, payloadOK := readAIHistoryCodexPayload(got.Payload)
		if !ok || !payloadOK || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(payload, wantPayload) {
			t.Errorf("%s\n got %+v %+v\nwant %+v %+v", line, got, payload, want, wantPayload)
		}
	}
}

// 필드 타입이 다른 줄은 읽을 수 있는 값을 쓰고, JSON이 아닌 줄만 Unknown으로 센다.
func TestAIHistoryRecordFallsBackOnATypeMismatch(t *testing.T) {
	path := writeAIHistoryFixture(t,
		`{"type":"user","cwd":"/kept","isMeta":"no","timestamp":"2026-12-01T00:00:00Z","message":{"content":"go"}}`,
		`{"type":"user","message":`,
		claudePrompt("2026-12-01T00:00:01Z", `[{"type":"text","text":7},{"type":"text","text":"ok"}]`),
	)
	record, err := parseAIHistoryRecord("claude", path, false)
	if err != nil {
		t.Fatal(err)
	}
	if record.Cwd != "/kept" || record.Unknown != 1 || len(record.Turns) != 2 || record.Turns[0].Prompt != "go" || record.Turns[1].Prompt != "ok" {
		t.Fatalf("record %+v", record)
	}
}
