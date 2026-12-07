package edc

import (
	"context"
	"strings"
	"testing"
)

// fileTestInspectors는 등록된 검사기를 inspectors로 바꾸고 테스트가 끝나면 되돌린다. 다른 task의 검사기가 결과에 섞이지 않는다.
func fileTestInspectors(t *testing.T, inspectors ...fileInspector) {
	t.Helper()
	saved := fileInspectors
	fileInspectors = nil
	t.Cleanup(func() { fileInspectors = saved })
	for _, inspector := range inspectors {
		registerFileInspector(inspector)
	}
}

func fileTestAlways(*fileFacts) bool { return true }

func TestFileInspectorDriverRunsInOrderAndMergesOutput(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a.txt", []byte("hello\n"))
	var calls []string
	fileTestInspectors(t,
		fileInspector{Name: "second", Order: 120, Applies: fileTestAlways, Inspect: func(_ context.Context, f *fileFacts) fileOutput {
			calls = append(calls, "second")
			return fileOutput{
				Metrics:  map[string]any{"second_count": 2},
				Sections: []fileSection{{Title: "Second section", Lines: []fileLine{{Label: "second label", Value: "v\x1b[31m2"}}}},
				Warnings: []string{"second warning"},
				Next:     []string{"edc second"},
			}
		}},
		fileInspector{Name: "first", Order: 110, Applies: fileTestAlways, Inspect: func(_ context.Context, f *fileFacts) fileOutput {
			calls = append(calls, "first")
			if f.Kind != "regular" || f.Type != "text" || len(f.Head) == 0 || !f.Single || f.Src == nil {
				t.Errorf("facts: %+v", f)
			}
			return fileOutput{
				Metrics:  map[string]any{"first_name": "a"},
				Sections: []fileSection{{Title: "First section", Lines: []fileLine{{Label: "first label", Value: "v1"}}}},
				Next:     []string{"edc first"},
			}
		}},
		fileInspector{Name: "boom", Order: 130, Applies: fileTestAlways, Inspect: func(context.Context, *fileFacts) fileOutput {
			calls = append(calls, "boom")
			panic("inspector bug")
		}},
		fileInspector{Name: "never", Order: 100, Applies: func(*fileFacts) bool { return false }, Inspect: func(context.Context, *fileFacts) fileOutput {
			t.Error("an inspector that does not apply ran")
			return fileOutput{}
		}},
	)
	code, report := fileTestJSON(t, nil, path)
	result := fileTestOne(t, report)
	if code != 0 || strings.Join(calls, ",") != "first,second,boom" {
		t.Fatalf("code %d calls %v", code, calls)
	}
	if result.Status != StatusWarn || result.Metrics["first_name"] != "a" || result.Metrics["second_count"] != float64(2) {
		t.Fatalf("result: %+v", result)
	}
	warnings := strings.Join(result.Warnings, "|")
	if !strings.Contains(warnings, "second warning") || !strings.Contains(warnings, "boom: internal error") {
		t.Fatalf("warnings: %q", result.Warnings)
	}
	if result.Next != "edc first" {
		t.Fatalf("next: %q", result.Next)
	}
	if next, _ := result.Metrics["next"].([]interface{}); len(next) != 2 || next[0] != "edc first" || next[1] != "edc second" {
		t.Fatalf("metrics next: %#v", result.Metrics["next"])
	}

	calls = nil
	_, output := fileTestTerminal(t, nil, path)
	first, second := strings.Index(output, "First section"), strings.Index(output, "Second section")
	if first < 0 || second < first || !strings.Contains(output, "second label") || !strings.Contains(output, "edc second") || strings.Contains(output, "\x1b") {
		t.Fatalf("terminal output:\n%s", output)
	}
}

func TestFileInspectorFailMakesTheResultFail(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	fileTestInspectors(t, fileInspector{Name: "broken", Order: 100, Applies: fileTestAlways, Inspect: func(context.Context, *fileFacts) fileOutput {
		return fileOutput{Fail: "cannot read it"}
	}})
	code, report := fileTestJSON(t, nil, path)
	result := fileTestOne(t, report)
	if code != 1 || result.Status != StatusFail || result.Error == nil || result.Error.Message != "cannot read it" {
		t.Fatalf("code %d result %+v", code, result)
	}
}

func TestFileInspectorNotMeasuredListsAreJoined(t *testing.T) {
	path := fileTestWrite(t, t.TempDir(), "a", []byte("x"))
	inspect := func(what string) func(context.Context, *fileFacts) fileOutput {
		return func(_ context.Context, f *fileFacts) fileOutput { return fileNotMeasured(f, what) }
	}
	fileTestInspectors(t,
		fileInspector{Name: "one", Order: 100, Applies: fileTestAlways, Inspect: inspect("line count")},
		fileInspector{Name: "two", Order: 101, Applies: fileTestAlways, Inspect: inspect("sha256")},
	)
	_, report := fileTestJSON(t, nil, path)
	result := fileTestOne(t, report)
	listed, _ := result.Metrics["not_measured"].([]interface{})
	if len(listed) != 2 || result.Status != StatusPass {
		t.Fatalf("result: %+v", result)
	}
	if next, _ := result.Metrics["next"].([]interface{}); !strings.HasPrefix(result.Next, "edc file --full ") || len(next) != 1 {
		t.Fatalf("the same command is listed once: %q %#v", result.Next, result.Metrics["next"])
	}
}

func TestFileInspectorDuplicateNamePanics(t *testing.T) {
	fileTestInspectors(t, fileInspector{Name: "same", Applies: fileTestAlways, Inspect: func(context.Context, *fileFacts) fileOutput { return fileOutput{} }})
	defer func() {
		if recover() == nil {
			t.Fatal("a duplicate name must panic")
		}
	}()
	registerFileInspector(fileInspector{Name: "same", Applies: fileTestAlways, Inspect: func(context.Context, *fileFacts) fileOutput { return fileOutput{} }})
}
