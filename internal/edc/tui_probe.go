package edc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

const (
	// probeLiveDelay는 이 시간 안에 끝나는 probe에는 실시간 화면을 띄우지 않는다.
	// 즉시 끝나는 probe에 TUI를 띄우면 terminal 질의 응답이 shell로 새어 나온다.
	probeLiveDelay = 300 * time.Millisecond
	// probeLineWidth는 terminal 폭을 모를 때 쓰는 기본 폭이다.
	probeLineWidth = 80
)

// cutEvidenceProbes는 결과 줄이 화면 폭에서 잘렸을 때 -v 없이 evidence를 보이는 probe다. 결과 줄의 값이 곧 답인 probe를 등록한다.
var cutEvidenceProbes = map[string]bool{}

// probeModel은 항상 한 줄만 그린다. 줄 수가 변하지 않아 화면에 잔상이 남지 않는다.
type probeModel struct {
	name       string
	target     string
	latest     string
	result     Result
	done       bool
	spinner    spinner.Model
	started    time.Time
	now        func() time.Time
	color      bool
	redact     bool
	width      int
	cancelling bool
	cancel     context.CancelFunc
}

type probeResultMsg struct{ result Result }

type probeLogMsg struct{ line string }

func newProbeModel(name, target, latest string, color, redact bool, cancel context.CancelFunc) probeModel {
	return probeModel{
		name: name, target: target, latest: latest, spinner: liveSpinner(), started: time.Now(),
		now: time.Now, color: color, redact: redact, width: probeLineWidth, cancel: cancel,
	}
}

func (model probeModel) Init() tea.Cmd { return model.spinner.Tick }

func (model probeModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch value := msg.(type) {
	case probeResultMsg:
		model.result = value.result
		model.done = true
		return model, tea.Quit
	case probeLogMsg:
		model.latest = value.line
		return model, nil
	case tea.WindowSizeMsg:
		model.width = value.Width
		return model, nil
	case tea.KeyPressMsg:
		if value.String() == "ctrl+c" {
			if model.cancelling {
				return model, tea.Quit
			}
			model.cancelling = true
			if model.cancel != nil {
				model.cancel()
			}
		}
		return model, nil
	case spinner.TickMsg:
		if model.done {
			return model, nil
		}
		var cmd tea.Cmd
		model.spinner, cmd = model.spinner.Update(value)
		return model, cmd
	}
	return model, nil
}

func (model probeModel) View() tea.View {
	if model.done {
		// 폭보다 긴 결과 줄은 terminal이 표시 없이 자른다. 진행 줄처럼 "…"를 붙여 잘린 것을 보인다.
		return liveFrame(truncateLine(model.resultLine(), model.width), 1)
	}
	line := fmt.Sprintf(resultLineFormat, resultPendingStatus(model.spinner.View(), model.color), model.name, model.detail())
	return liveFrame(truncateLine(line, model.width), 1)
}

// resultLine은 끝난 화면에 남기는 결과 줄이다.
func (model probeModel) resultLine() string {
	line := formatResultLine(model.result, model.color)
	if model.redact {
		line = redactIPAddresses(line)
	}
	return line
}

// resultLineWhole은 결과 줄이 폭에서 잘리지 않고 화면에 남았는지다.
func (model probeModel) resultLineWhole() bool {
	return model.done && (model.width <= 0 || liveWidth(strings.TrimRight(model.resultLine(), "\n")) <= model.width)
}

func (model probeModel) detail() string {
	if model.cancelling {
		return T("observe.probe.cancelling")
	}
	detail := model.elapsed()
	if model.target != "" {
		detail = model.target + "  " + detail
	}
	if model.latest != "" {
		detail += "  ·  " + model.redactLine(model.latest)
	}
	return detail
}

func (model probeModel) redactLine(line string) string {
	if model.redact {
		return redactIPAddresses(line)
	}
	return line
}

func (model probeModel) elapsed() string {
	return model.now().Sub(model.started).Round(liveElapsedPrecision).String()
}

// truncateLine은 줄이 접혀 화면 높이가 늘어나지 않게 자른다.
func truncateLine(line string, width int) string {
	if width <= 0 {
		return line
	}
	trimmed := strings.TrimRight(line, "\n")
	if liveWidth(trimmed) <= width {
		return line
	}
	// "…"까지 폭 안에 드는 가장 긴 앞부분을 찾는다. 앞부분의 폭은 길어질수록 줄지 않으므로 이분 탐색한다. 한 글자씩
	// 줄이며 폭을 다시 재면 4KiB 줄 하나에 200ms가 넘게 걸려, 화면을 그릴 때마다 키 입력이 밀렸다.
	runes := []rune(trimmed)
	low, high := 0, len(runes)
	for low < high {
		middle := (low + high + 1) / 2
		if liveWidth(string(runes[:middle]))+1 <= width {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return string(runes[:low]) + "…\n"
}

// probeProgress는 command 출력의 마지막 줄을 들고 있다가, 화면이 뜨면 이어서 전달한다.
type probeProgress struct {
	mu     sync.Mutex
	latest string
	live   *liveProgram
}

func (progress *probeProgress) observe(line string) {
	progress.mu.Lock()
	progress.latest = line
	live := progress.live
	progress.mu.Unlock()
	live.send(probeLogMsg{line: line})
}

// attach는 화면을 붙이고 그때까지 모인 마지막 줄을 돌려준다.
func (progress *probeProgress) attach(live *liveProgram) string {
	progress.mu.Lock()
	defer progress.mu.Unlock()
	progress.live = live
	return progress.latest
}

func (progress *probeProgress) snapshot() string {
	progress.mu.Lock()
	defer progress.mu.Unlock()
	return progress.latest
}

// startPendingLine은 결과가 여럿인 명령이 원천을 모으는 동안 대기 줄 하나를 그린다. delay 안에 끝나면 아무것도 그리지 않는다.
// bubbletea를 띄우지 않고 \r로 다시 그려 terminal 질의를 보내지 않는다. 돌려준 함수는 대기 줄을 지우고 그리기가 끝날 때까지 기다린다.
func startPendingLine(writer io.Writer, name string, color bool, delay time.Duration) func() {
	started := time.Now()
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-done:
			return
		case <-time.After(delay):
		}
		ticker := time.NewTicker(liveSpinnerFPS)
		defer ticker.Stop()
		for frame := 0; ; frame++ {
			spinner := liveSpinnerFrames[frame%len(liveSpinnerFrames)]
			if color {
				spinner = richPaint(spinner, richMagenta, false)
			}
			elapsed := time.Since(started).Round(liveElapsedPrecision).String()
			fmt.Fprint(writer, "\r\033[K"+strings.TrimSuffix(fmt.Sprintf(resultLineFormat, resultPendingStatus(spinner, color), name, elapsed), "\n"))
			select {
			case <-done:
				fmt.Fprint(writer, "\r\033[K")
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// runProbeLive는 probe 하나를 한 줄로 보여 준다. probeLiveDelay 안에 끝나면 화면 없이 결과만 출력한다.
// probeCancelledByUser는 사용자가 Ctrl-C로 probe를 멈췄는지다. ctx에는 --timeout 기한도 걸려 있어 기한이 지나도 ctx.Err()가
// 채워지는데, 그때의 판정은 취소가 아니라 probe의 결과(시간 초과 실패)다.
func probeCancelledByUser(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled)
}

func runProbeLive(ctx context.Context, cancel context.CancelFunc, probeID, target string, options commonOptions, version string, started time.Time, targetInfo map[string]interface{}, probe func(context.Context) Result) int {
	progress := &probeProgress{}
	finished := make(chan Result, 1)
	go func() { finished <- probe(withProbeObserver(ctx, progress.observe)) }()
	select {
	case result := <-finished:
		return emit(options, buildReport(version, started, targetInfo, []Result{result}, options.redact))
	case <-time.After(probeLiveDelay):
	}
	model := newProbeModel(probeID, target, progress.snapshot(), true, options.redact, cancel)
	live, err := startLiveProgram(model, cancel, tea.WithInput(os.Stdin), tea.WithOutput(os.Stdout))
	if err != nil {
		fmt.Fprintln(os.Stderr, T("observe.live.start_failed", err))
		return emit(options, buildReport(version, started, targetInfo, []Result{<-finished}, options.redact))
	}
	if latest := progress.attach(live); latest != "" {
		live.send(probeLogMsg{line: latest})
	}
	result := <-finished
	// finish가 Run을 끝내면 onExit이 cancel을 부르므로, 사용자 취소 여부는 그 전에 읽는다.
	cancelled := probeCancelledByUser(ctx)
	final, err := live.finish(probeResultMsg{result: result})
	if err != nil {
		fmt.Fprintln(os.Stderr, T("observe.live.exit_error", err))
	}
	report := buildReport(version, started, targetInfo, []Result{result}, options.redact)
	shown, ok := final.(probeModel)
	printProbeEnd(os.Stdout, report.Results[0], ok && shown.resultLineWhole(), options.verbose)
	if cancelled {
		fmt.Fprintln(os.Stderr, errProbeCancelled)
		return 4
	}
	return exitCode(report.Results)
}

// printProbeEnd는 화면에 남은 결과 줄 아래의 출력이다. 줄이 잘리지 않았으면(whole), probeLiveDelay 안에 끝나 emit으로 나간
// 실행과 같은 상세를 낸다.
func printProbeEnd(writer io.Writer, result Result, whole, verbose bool) {
	if whole {
		printResultDetailBelowLine(writer, result, verbose, true)
	} else {
		printResultDetail(writer, result, verbose || cutEvidenceProbes[result.Probe], true)
	}
	printResultSummary(writer, []Result{result}, true)
}
