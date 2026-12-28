package edc

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeRemoteRunner struct {
	mu      sync.Mutex
	calls   []string
	results map[string]remoteCommandResult
	delay   time.Duration
	active  int
	maxSeen int
	onRun   func()
}

func (runner *fakeRemoteRunner) Run(_ context.Context, target, command string, _ time.Duration, stream io.Writer) remoteCommandResult {
	key := target + "|" + command
	runner.mu.Lock()
	runner.calls = append(runner.calls, key)
	result := runner.results[key]
	runner.active++
	if runner.active > runner.maxSeen {
		runner.maxSeen = runner.active
	}
	onRun := runner.onRun
	runner.mu.Unlock()
	if onRun != nil {
		onRun()
	}
	if runner.delay > 0 {
		time.Sleep(runner.delay)
	}
	if stream != nil {
		_, _ = io.WriteString(stream, result.Output)
	}
	runner.mu.Lock()
	runner.active--
	runner.mu.Unlock()
	return result
}

func (runner *fakeRemoteRunner) Upload(ctx context.Context, target, source, destination, mode string, timeout time.Duration, stream io.Writer) remoteCommandResult {
	command := "upload " + source + " → " + destination
	if mode != "" {
		command += " mode " + mode
	}
	return runner.Run(ctx, target, command, timeout, stream)
}

func TestRemoteRunSequentialAndContinue(t *testing.T) {
	hosts := []remoteHost{{Name: "one", Target: "one-alias"}, {Name: "two", Target: "two-alias"}}
	recipe := remoteRecipe{Name: "daily", Steps: []remoteStep{{Name: "gk", Command: "gk update", Verify: "gk --version", Timeout: time.Minute}, {Name: "xm", Command: "xm update", Verify: "xm --version", Timeout: time.Minute}}}
	runner := &fakeRemoteRunner{results: map[string]remoteCommandResult{
		"one-alias|gk --version": {ExitCode: 1, Err: errors.New("not installed")},
	}}
	results := executeRemoteRecipe(context.Background(), hosts, recipe, runner)
	wantCalls := []string{"one-alias|gk update", "one-alias|gk --version", "two-alias|gk update", "two-alias|gk --version", "two-alias|xm update", "two-alias|xm --version"}
	if len(runner.calls) != len(wantCalls) {
		t.Fatalf("calls = %#v", runner.calls)
	}
	for index := range wantCalls {
		if runner.calls[index] != wantCalls[index] {
			t.Fatalf("calls = %#v", runner.calls)
		}
	}
	if len(results) != 4 || results[0].Status != StatusFail || results[1].Status != StatusSkip || results[2].Status != StatusPass || exitCode(results) != 1 {
		t.Fatalf("results = %#v", results)
	}
}

func TestRemoteTaggedStepsRunOnMatchingHostsOnly(t *testing.T) {
	hosts := []remoteHost{{Name: "server", Target: "server", Tags: []string{"linux"}}, {Name: "laptop", Target: "laptop", Tags: []string{"mac"}}}
	recipe := remoteRecipe{Name: "daily", Steps: []remoteStep{
		{Name: "git-kit", Command: "git-kit update", Verify: "git-kit --version", Timeout: time.Minute},
		{Name: "brew", Command: "brew upgrade", Verify: "brew --version", Timeout: time.Minute, Tags: []string{"mac"}},
	}}
	runner := &fakeRemoteRunner{results: map[string]remoteCommandResult{}}
	results := executeRemoteRecipe(context.Background(), hosts, recipe, runner)
	want := []string{"remote.server.git-kit", "remote.laptop.git-kit", "remote.laptop.brew"}
	if len(results) != len(want) {
		t.Fatalf("results = %#v", results)
	}
	for index, probe := range want {
		if results[index].Probe != probe {
			t.Fatalf("probe %d = %q, want %q", index, results[index].Probe, probe)
		}
	}
	for _, call := range runner.calls {
		if strings.HasPrefix(call, "server|brew") {
			t.Fatalf("tagged step reached the wrong host: %#v", runner.calls)
		}
	}
}

func TestRemoteStepWithoutVerifyUsesCommandResult(t *testing.T) {
	hosts := []remoteHost{{Name: "one", Target: "one"}}
	recipe := remoteRecipe{Name: "daily", Steps: []remoteStep{
		{Name: "brew", Command: "brew update", Timeout: time.Minute},
		{Name: "broken", Command: "missing", Timeout: time.Minute},
	}}
	runner := &fakeRemoteRunner{results: map[string]remoteCommandResult{"one|missing": {ExitCode: 127, Err: errors.New("not found")}}}
	results := executeRemoteRecipe(context.Background(), hosts, recipe, runner)
	if len(runner.calls) != 2 {
		t.Fatalf("verify must not run: %#v", runner.calls)
	}
	if results[0].Status != StatusPass || results[0].Metrics["verify_status"] != "none" {
		t.Fatalf("result = %#v", results[0])
	}
	if !strings.Contains(results[0].Summary, T("remote.result.command_ran", "one", "brew")) {
		t.Fatalf("summary = %q", results[0].Summary)
	}
	if results[1].Status != StatusFail {
		t.Fatalf("command failure must fail the step: %#v", results[1])
	}
}

func TestRemoteUploadRunsAndVerifies(t *testing.T) {
	hosts := []remoteHost{{Name: "one", Target: "one-alias"}}
	recipe := remoteRecipe{Name: "deploy", Steps: []remoteStep{{
		Name: "config", Command: "upload ./app.yaml → /tmp/app.yaml  mode 0644",
		Upload: &remoteUpload{Source: "./app.yaml", Destination: "/tmp/app.yaml", Mode: "0644"},
		Verify: "test -f /tmp/app.yaml", Timeout: time.Minute,
	}}}
	runner := &fakeRemoteRunner{results: map[string]remoteCommandResult{}}
	results := executeRemoteRecipe(context.Background(), hosts, recipe, runner)
	if len(results) != 1 || results[0].Status != StatusPass {
		t.Fatalf("results = %#v", results)
	}
	wantCalls := []string{"one-alias|upload ./app.yaml → /tmp/app.yaml mode 0644", "one-alias|test -f /tmp/app.yaml"}
	if len(runner.calls) != len(wantCalls) {
		t.Fatalf("calls = %#v", runner.calls)
	}
	for index, want := range wantCalls {
		if runner.calls[index] != want {
			t.Fatalf("calls = %#v", runner.calls)
		}
	}
}

func TestRemoteResultsStreamWhileRunning(t *testing.T) {
	hosts := []remoteHost{{Name: "one", Target: "one"}}
	recipe := remoteRecipe{Name: "daily", Steps: []remoteStep{{Name: "gk", Command: "gk update", Verify: "gk --version", Timeout: time.Minute}, {Name: "xm", Command: "xm update", Verify: "xm --version", Timeout: time.Minute}}}
	runner := &fakeRemoteRunner{results: map[string]remoteCommandResult{"one|xm update": {ExitCode: 1, Err: errors.New("boom")}}}
	var output strings.Builder
	display := newRemoteDisplay(&output, remoteDisplayOptions{results: true})
	results := executeRemoteRecipeWithOptions(context.Background(), hosts, recipe, runner, 1, display)
	display.Close()
	text := output.String()
	passIndex := strings.Index(text, "PASS  one.gk")
	failIndex := strings.Index(text, "FAIL  one.xm")
	if passIndex < 0 || failIndex < passIndex {
		t.Fatalf("streamed results = %q", text)
	}
	if strings.Contains(text, "pass  ·") || strings.Contains(text, "ERROR  one.xm") {
		t.Fatalf("streamed output must carry result lines only: %q", text)
	}
	var tail strings.Builder
	printResultTail(&tail, results, false, false)
	if strings.Contains(tail.String(), "PASS  one.gk") {
		t.Fatalf("final output repeats result lines: %q", tail.String())
	}
	if !strings.Contains(tail.String(), "ERROR  one.xm") || !strings.Contains(tail.String(), "1 pass") {
		t.Fatalf("final output = %q", tail.String())
	}
}

// 취소된 실행은 ssh 실패가 아니라 SKIP으로 남아야 한다.
func TestRemoteCancelledStepsAreSkipped(t *testing.T) {
	hosts := []remoteHost{{Name: "one", Target: "one"}}
	recipe := remoteRecipe{Name: "daily", Steps: []remoteStep{
		{Name: "gk", Command: "gk update", Timeout: time.Minute},
		{Name: "xm", Command: "xm update", Timeout: time.Minute},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	runner := &fakeRemoteRunner{results: map[string]remoteCommandResult{}, onRun: cancel}
	results := executeRemoteRecipe(ctx, hosts, recipe, runner)
	if len(runner.calls) != 1 {
		t.Fatalf("cancellation must stop later steps: %#v", runner.calls)
	}
	if len(results) != 2 {
		t.Fatalf("results = %#v", results)
	}
	for _, result := range results {
		if result.Status != StatusSkip || result.Metrics["command_status"] != "cancelled" {
			t.Fatalf("result = %#v", result)
		}
	}
	if exitCode(results) != 0 {
		t.Fatal("cancelled steps must not report a probe failure")
	}
}

func TestRemoteExecOutputLimit(t *testing.T) {
	buffer := &remoteLimitedBuffer{limit: 4}
	if written, err := buffer.Write([]byte("abcdef")); err != nil || written != 6 {
		t.Fatalf("write = %d, %v", written, err)
	}
	if buffer.String() != "abcd" || !buffer.Truncated() {
		t.Fatalf("buffer = %q, truncated = %v", buffer.String(), buffer.Truncated())
	}
}

func TestRemoteRunRejectsNonTerminalWithoutGroup(t *testing.T) {
	if code := runRemoteRun("", nil, "test"); code != 2 {
		t.Fatalf("non-terminal no-argument exit code = %d", code)
	}
	if code := runRemoteRun("", []string{"--inventory", "inventory.yaml"}, "test"); code != 2 {
		t.Fatalf("missing recipe and group exit code = %d", code)
	}
}

func TestRemoteGroupArgumentSplit(t *testing.T) {
	cases := []struct {
		args  []string
		group string
		rest  []string
	}{
		{args: nil, group: "", rest: nil},
		{args: []string{"daily"}, group: "daily", rest: []string{}},
		{args: []string{"daily", "-f"}, group: "daily", rest: []string{"-f"}},
		{args: []string{"daily", "--recipe", "brew.yaml"}, group: "daily", rest: []string{"--recipe", "brew.yaml"}},
		{args: []string{"-f", "daily"}, group: "", rest: []string{"-f", "daily"}},
		{args: []string{"--group", "daily"}, group: "", rest: []string{"--group", "daily"}},
	}
	for _, item := range cases {
		group, rest := splitRemoteGroupArgument(item.args)
		if group != item.group || strings.Join(rest, " ") != strings.Join(item.rest, " ") {
			t.Fatalf("args %v split into %q and %v", item.args, group, rest)
		}
	}
}

func TestRemoteGroupArgumentResolution(t *testing.T) {
	for _, item := range []struct {
		leading   string
		flagValue string
		rest      []string
		group     string
	}{
		{group: ""},
		{leading: "daily", group: "daily"},
		{flagValue: "daily", group: "daily"},
		{rest: []string{"daily"}, group: "daily"},
	} {
		group, err := remoteGroupArgument(item.leading, item.flagValue, item.rest)
		if err != nil || group != item.group {
			t.Fatalf("resolution of %#v = %q, %v", item, group, err)
		}
	}
	for _, item := range []struct {
		leading   string
		flagValue string
		rest      []string
		message   string
	}{
		{leading: "daily", flagValue: "daily", message: T("remote.error.group_once")},
		{leading: "daily", rest: []string{"weekly"}, message: T("remote.error.group_once")},
		{rest: []string{"daily", "weekly"}, message: T("remote.error.group_once")},
		{leading: "run", message: "edc remote <group>"},
		{leading: "list", message: T("remote.error.reserved_group", "list")},
		{flagValue: "groups", message: T("remote.error.reserved_group", "groups")},
	} {
		group, err := remoteGroupArgument(item.leading, item.flagValue, item.rest)
		if err == nil || !strings.Contains(err.Error(), item.message) {
			t.Fatalf("resolution of %#v = %q, %v", item, group, err)
		}
	}
}

func TestRemoteExecutionErrorClassification(t *testing.T) {
	sshError := remoteExecutionError("command", time.Minute, remoteCommandResult{ExitCode: 255, Err: errors.New("authentication failed")})
	if sshError.Kind != "ssh" {
		t.Fatalf("ssh error = %#v", sshError)
	}
	timeoutError := remoteExecutionError("verify", time.Minute, remoteCommandResult{ExitCode: -1, TimedOut: true, Err: context.DeadlineExceeded})
	if timeoutError.Kind != "timeout" || !strings.Contains(timeoutError.Message, "verify timeout") {
		t.Fatalf("timeout error = %#v", timeoutError)
	}
}

func TestRemoteRunParallelHostsAndStableResults(t *testing.T) {
	hosts := []remoteHost{{Name: "one", Target: "one"}, {Name: "two", Target: "two"}, {Name: "three", Target: "three"}}
	recipe := remoteRecipe{Name: "daily", Steps: []remoteStep{{Name: "update", Command: "update", Verify: "verify", Timeout: time.Second}}}
	runner := &fakeRemoteRunner{results: map[string]remoteCommandResult{}, delay: 20 * time.Millisecond}
	results := executeRemoteRecipeWithOptions(context.Background(), hosts, recipe, runner, 2, nil)
	if runner.maxSeen != 2 {
		t.Fatalf("max concurrency = %d", runner.maxSeen)
	}
	for index, host := range hosts {
		if results[index].Metrics["host"] != host.Name {
			t.Fatalf("results are not in inventory order: %#v", results)
		}
	}
}

// /dev/null과 pipe는 character device이거나 그렇게 보이지만 terminal이 아니다. mode만 보면
// 출력을 /dev/null로 돌린 실행이 키 입력을 기다리는 화면에서 멈춘다.
func TestIsTerminalRejectsNonTerminals(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	if isTerminal(devNull) {
		t.Fatal("/dev/null must not count as a terminal")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if isTerminal(writer) {
		t.Fatal("a pipe must not count as a terminal")
	}
}

func TestRemoteStepWarnsOnFailureAndContinues(t *testing.T) {
	host := remoteHost{Name: "one", Target: "one"}
	failed := errors.New("exit status 1")
	for _, test := range []struct {
		name    string
		step    remoteStep
		results map[string]remoteCommandResult
		status  Status
		reason  string
	}{
		{"command", remoteStep{Command: "check"}, map[string]remoteCommandResult{"one|check": {ExitCode: 1, Err: failed, Output: "loading\nnot logged in\n"}}, StatusWarn, "not logged in"},
		{"no output", remoteStep{Command: "check"}, map[string]remoteCommandResult{"one|check": {ExitCode: 1, Err: failed}}, StatusWarn, "exit status 1"},
		{"verify", remoteStep{Command: "check", Verify: "probe"}, map[string]remoteCommandResult{"one|probe": {ExitCode: 1, Err: failed, Output: "expired"}}, StatusWarn, "expired"},
		{"timeout", remoteStep{Command: "check"}, map[string]remoteCommandResult{"one|check": {ExitCode: -1, Err: failed, TimedOut: true, Output: "loading"}}, StatusWarn, "command timeout: 1m0s"},
		{"ssh", remoteStep{Command: "check"}, map[string]remoteCommandResult{"one|check": {ExitCode: 255, Err: failed, Output: "connection refused"}}, StatusFail, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.step.Name, test.step.Timeout, test.step.WarnOnFailure = "login", time.Minute, true
			recipe := remoteRecipe{Name: "daily", Steps: []remoteStep{test.step, {Name: "next", Command: "next", Timeout: time.Minute}}}
			results := executeRemoteRecipe(context.Background(), []remoteHost{host}, recipe, &fakeRemoteRunner{results: test.results})
			next, code := StatusPass, 0
			if test.status == StatusFail {
				next, code = StatusSkip, 1
			}
			if results[0].Status != test.status || results[1].Status != next || exitCode(results) != code {
				t.Fatalf("results = %+v", results)
			}
			if test.reason != "" && (len(results[0].Warnings) != 1 || results[0].Warnings[0] != "one.login: "+test.reason) {
				t.Fatalf("warnings = %q", results[0].Warnings)
			}
		})
	}
}
