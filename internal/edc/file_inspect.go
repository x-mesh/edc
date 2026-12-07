package edc

import (
	"context"
	"io/fs"
	"slices"
	"sort"
)

// fileFacts는 경로 하나에 대해 identity와 header 단계가 알아낸 사실이다. 검사기는 이 값을 읽기만 한다.
type fileFacts struct {
	// Path는 받은 그대로의 경로, RealPath는 EvalSymlinks 결과다. 실패하면 빈 문자열이다.
	Path, RealPath string
	// Kind는 regular, directory, symlink, fifo, socket, char_device, block_device 가운데 하나다.
	Kind string
	// Info는 Path의 Lstat, Target은 RealPath의 Stat이다. Target은 실패하면 nil이다.
	Info   fs.FileInfo
	Target fs.FileInfo
	// Head는 파일 앞의 최대 fileHeadBytes 바이트다. 파일을 열지 않았으면 nil이다.
	Head       []byte
	Type       string
	TypeDetail string
	// Single이면 경로를 하나만 받았다. 호스트 전체를 뒤지는 조회(여는 process, 패키지)는 이때만 한다.
	Single                      bool
	Full, Hash, Verbose, Redact bool
	Src                         *fileSources
}

// fileLine의 Value는 화면에 쓰기 전에 viewSanitize를 거친다.
type fileLine struct{ Label, Value string }

type fileSection struct {
	// Title은 이미 번역한 제목이다.
	Title string
	Lines []fileLine
}

// fileOutput은 검사기 하나가 경로 하나의 Result에 더하는 것이다.
type fileOutput struct {
	// Metrics의 키는 검사기 Name으로 시작한다("cert_expiry", "text_lines").
	Metrics  map[string]any
	Sections []fileSection
	// Warnings가 있으면 Result는 적어도 warn이다.
	Warnings []string
	// Fail이 비어 있지 않으면 Result는 fail이다.
	Fail string
	Next []string
}

type fileInspector struct {
	Name string
	// Order는 실행하고 그리는 순서다. stage 1이 0-99를 쓴다.
	Order   int
	Applies func(f *fileFacts) bool
	Inspect func(ctx context.Context, f *fileFacts) fileOutput
}

var fileInspectors []fileInspector

// registerFileInspector는 검사기 파일의 init에서 부른다. 같은 Name이 두 번 오면 metrics 키가 겹치므로 panic한다.
func registerFileInspector(inspector fileInspector) {
	for _, existing := range fileInspectors {
		if existing.Name == inspector.Name {
			panic("edc file: inspector " + inspector.Name + " is registered twice")
		}
	}
	fileInspectors = append(fileInspectors, inspector)
}

// fileInspectorsInOrder는 init 순서(파일 이름 순)가 아니라 Order로 정렬한 목록이다. 같은 Order는 Name 순이다.
func fileInspectorsInOrder() []fileInspector {
	ordered := append([]fileInspector(nil), fileInspectors...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Order != ordered[j].Order {
			return ordered[i].Order < ordered[j].Order
		}
		return ordered[i].Name < ordered[j].Name
	})
	return ordered
}

// fileNotMeasuredKey는 여러 검사기가 함께 쓰는 metrics 키다. 덮어쓰지 않고 목록을 잇는다.
const fileNotMeasuredKey = "not_measured"

// fileRunInspectors는 맞는 검사기를 Order 순으로 실행해 결과에 합친다. Result.Next는 문자열 하나라 첫 명령만 두고,
// 전체 목록은 metrics의 next에 둔다.
func fileRunInspectors(ctx context.Context, f *fileFacts, result *Result, sections *[]fileSection) {
	var next []string
	for _, inspector := range fileInspectorsInOrder() {
		if ctx.Err() != nil {
			break
		}
		output, ok := fileRunInspector(ctx, f, inspector)
		if !ok {
			result.Warnings = append(result.Warnings, T("file.inspector_failed", inspector.Name))
			continue
		}
		for key, value := range output.Metrics {
			if key == fileNotMeasuredKey {
				listed, _ := result.Metrics[key].([]string)
				added, _ := value.([]string)
				result.Metrics[key] = append(listed, added...)
				continue
			}
			result.Metrics[key] = value
		}
		*sections = append(*sections, output.Sections...)
		result.Warnings = append(result.Warnings, output.Warnings...)
		if output.Fail != "" {
			if result.Error == nil {
				result.Error = &DiagnosticError{Kind: inspector.Name, Message: output.Fail}
			} else {
				result.Warnings = append(result.Warnings, inspector.Name+": "+output.Fail)
			}
		}
		for _, command := range output.Next {
			if !slices.Contains(next, command) {
				next = append(next, command)
			}
		}
	}
	if len(next) > 0 {
		result.Metrics["next"] = next
		if result.Next == "" {
			result.Next = next[0]
		}
	}
}

// fileRunInspector는 검사기 하나의 panic을 막는다. 한 검사기의 결함이 같은 경로의 다른 사실과 다른 경로를 지우지 않게 한다.
func fileRunInspector(ctx context.Context, f *fileFacts, inspector fileInspector) (output fileOutput, ok bool) {
	defer func() {
		if recover() != nil {
			output, ok = fileOutput{}, false
		}
	}()
	if inspector.Applies == nil || !inspector.Applies(f) {
		return fileOutput{}, true
	}
	return inspector.Inspect(ctx, f), true
}
