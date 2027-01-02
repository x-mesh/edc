package edc

import "time"

type Status string

const (
	StatusPass Status = "pass"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
	StatusSkip Status = "skip"
)

type DiagnosticError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

type Evidence struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type Result struct {
	Probe      string                 `json:"probe"`
	Status     Status                 `json:"status"`
	StartedAt  time.Time              `json:"started_at"`
	DurationMS int64                  `json:"duration_ms"`
	Summary    string                 `json:"summary"`
	Collection *collectionObservation `json:"collection,omitempty"`
	// Next는 사용자가 이어서 실행할 명령이다. 문장 안에 넣지 않고 따로 두어 복사하기 쉽게 한다.
	Next     string                 `json:"next,omitempty"`
	Metrics  map[string]interface{} `json:"metrics,omitempty"`
	Evidence []Evidence             `json:"evidence,omitempty"`
	Warnings []string               `json:"warnings,omitempty"`
	Error    *DiagnosticError       `json:"error,omitempty"`
	// Debug는 tcp check --debug가 남기는 과정 기록이다. 결과 줄 아래에 그리고, JSON에도 그대로 남긴다.
	Debug []DebugLine `json:"debug,omitempty"`
}

// DebugLine은 --debug 기록의 한 줄이다. AtMS는 명령 시작부터의 경과이고, 0보다 작으면 시각 없이 그린다. Depth는 들여쓰기 단계다.
type DebugLine struct {
	AtMS  float64 `json:"at_ms"`
	Kind  string  `json:"kind"`
	Depth int     `json:"depth,omitempty"`
	Text  string  `json:"text"`
}

type ToolInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type RunInfo struct {
	ID         string    `json:"id"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
}

type RedactionInfo struct {
	Enabled bool `json:"enabled"`
	// KeyID가 같은 report끼리만 token을 비교할 수 있다. 키를 쓰기 전의 edc가 만든 report에는 없다.
	KeyID string `json:"key_id,omitempty"`
}

type Summary struct {
	Pass int `json:"pass"`
	Warn int `json:"warn"`
	Fail int `json:"fail"`
	Skip int `json:"skip"`
}

type Report struct {
	SchemaVersion string                 `json:"schema_version"`
	Tool          ToolInfo               `json:"tool"`
	Run           RunInfo                `json:"run"`
	Target        map[string]interface{} `json:"target,omitempty"`
	Host          map[string]interface{} `json:"host,omitempty"`
	Results       []Result               `json:"results"`
	Summary       Summary                `json:"summary"`
	Redaction     RedactionInfo          `json:"redaction"`
}

func summarize(results []Result) Summary {
	var summary Summary
	for _, result := range results {
		switch result.Status {
		case StatusPass:
			summary.Pass++
		case StatusWarn:
			summary.Warn++
		case StatusFail:
			summary.Fail++
		case StatusSkip:
			summary.Skip++
		}
	}
	return summary
}

func resultFromError(probe string, started time.Time, kind string, err error) Result {
	return Result{
		Probe: probe, Status: StatusFail, StartedAt: started.UTC(),
		DurationMS: time.Since(started).Milliseconds(),
		Summary:    err.Error(),
		Error:      &DiagnosticError{Kind: kind, Message: err.Error()},
	}
}
