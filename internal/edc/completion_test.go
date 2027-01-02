package edc

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestCompletionScriptsCoverCommandsAndRemoteFlags(t *testing.T) {
	for name, script := range map[string]string{"zsh": zshCompletion, "bash": bashCompletion} {
		for _, expected := range []string{"remote", "--dry-run", "--list", "--min-days", "--expect-status", "report", "diff", "edc completion groups", "log", "--stream", "--command-display", "--lock", "--no-overlap", "--max-size", "--keep-files", "--restart", "--max-restarts", "--restart-delay", "--kill-after", "never on-failure always", "stdout stderr both", "full name none"} {
			if !strings.Contains(script, expected) {
				t.Fatalf("%s completion does not mention %q", name, expected)
			}
		}
	}
	if !strings.Contains(zshCompletion, "1:separator:(--)") {
		t.Fatal("zsh log completion must require -- before the child command")
	}
	if !strings.Contains(bashCompletion, "COMP_WORDS[index]} == --") {
		t.Fatal("bash completion must stop parsing edc options after --")
	}
	if !strings.HasPrefix(zshCompletion, "#compdef edc\n") {
		t.Fatalf("zsh script must start with #compdef: %q", zshCompletion[:20])
	}
	if !strings.HasSuffix(strings.TrimSpace(bashCompletion), "complete -F _edc edc") {
		t.Fatal("bash script must register the completion function")
	}
	if !strings.Contains(zshCompletion, "--group-by[그룹 기준]:group:(source target port process event)") {
		t.Fatal("zsh trace completion must offer source, target, port, process, and event group values")
	}
	_, zshLog, found := strings.Cut(zshCompletion, "\n        log)\n")
	if !found {
		t.Fatal("zsh completion has no log case")
	}
	zshLog, _, found = strings.Cut(zshLog, "\n          ;;\n")
	if !found {
		t.Fatal("zsh log case has no end")
	}
	if !strings.Contains(zshLog, "'--timeout[") {
		t.Fatal("zsh log completion must offer --timeout")
	}
	if !strings.Contains(bashCompletion, "--group-by") {
		t.Fatal("bash trace completion must keep the group-by flag")
	}
	for _, line := range strings.Split(zshCompletion, "\n") {
		if strings.Contains(line, "(install|uninstall)") || (strings.Contains(line, "uninstall") && strings.Contains(line, "--listen")) {
			t.Fatalf("zsh serve completion offers serve options to uninstall: %s", line)
		}
	}
	for _, expected := range []string{"1::subcommand:(setup serve)", "'--group[inventory group의 top serve를 읽음]:group:_edc_remote_groups'", "'--tls-cert[", "'--record-interval[", "'--since[", "'--limit[", "'--step["} {
		if !strings.Contains(zshCompletion, expected) {
			t.Fatalf("zsh top completion does not mention %q", expected)
		}
	}
}

func TestCompletionOffersSemanticSearchContract(t *testing.T) {
	for name, script := range map[string]string{"zsh": zshCompletion, "bash": bashCompletion} {
		start := strings.Index(script, "search)")
		if start < 0 {
			t.Fatalf("%s completion misses search block", name)
		}
		block := script[start:]
		// search 구역만 본다. 뒤따르는 명령의 구역에 같은 옵션이 있어도 통과하면 안 된다.
		end := strings.Index(block, map[string]string{"zsh": "\n      esac", "bash": "\n    tunnel)"}[name])
		if end < 0 {
			t.Fatalf("%s completion: the end of the search block is not found", name)
		}
		block = block[:end]
		if !strings.Contains(block, "index") || !strings.Contains(block, "model") || !strings.Contains(block, "--limit") || !strings.Contains(block, "--json") || !strings.Contains(block, "--yes") ||
			!strings.Contains(block, "--name") || !strings.Contains(block, "--text") || !strings.Contains(block, "--meaning") {
			t.Fatalf("%s completion misses semantic search contract", name)
		}
		if name == "zsh" && !strings.Contains(block, "query or path") {
			t.Fatal("zsh completion must describe query and path positionals")
		}
	}
	if !strings.Contains(zshCompletion, "if [[ $words[3] == model ]]; then") || !strings.Contains(zshCompletion, "'2:action:(clear)'") {
		t.Fatal("zsh completion must offer only model clear under edc search model")
	}
}

func TestCompletionOffersTraceClickHouse(t *testing.T) {
	if !strings.Contains(zshCompletion, "clickhouse) _arguments") {
		t.Fatal("zsh trace completion must list clickhouse and its options")
	}
	for _, option := range []string{"--slow[", "--show-secrets[", "--port[ClickHouse", "--http-port[ClickHouse HTTP"} {
		line := zshCompletion[strings.Index(zshCompletion, "clickhouse) _arguments"):]
		line = line[:strings.Index(line, "\n")]
		if !strings.Contains(line, option) {
			t.Fatalf("zsh trace clickhouse completion misses %q", option)
		}
	}
}

func TestCompletionGroupsListInventoryGroups(t *testing.T) {
	cwd := t.TempDir()
	writeRemoteFixture(t, filepath.Join(cwd, "inventory.yaml"), "hosts: [{name: one}]\ngroups: {weekly: [one], daily: [one]}\n")
	var output strings.Builder
	if code := writeCompletionGroups(&output, cwd, t.TempDir()); code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	if output.String() != "daily\nweekly\n" {
		t.Fatalf("groups = %q", output.String())
	}
	if code := writeCompletionGroups(&strings.Builder{}, t.TempDir(), t.TempDir()); code != 2 {
		t.Fatalf("missing inventory exit code = %d", code)
	}
}

func TestCompletionGroupsUsesConfiguredInventory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom.yaml")
	writeRemoteFixture(t, path, "hosts: [{name: one}]\ngroups: {configured: [one]}\n")
	var output strings.Builder
	if code := writeCompletionGroupsWithPath(&output, t.TempDir(), t.TempDir(), path); code != 0 || output.String() != "configured\n" {
		t.Fatalf("code=%d output=%q", code, output.String())
	}
}

func TestBashPathAndOptionCompletion(t *testing.T) {
	dir := t.TempDir()
	name := "sample file.gz"
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "-second.log"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sample dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ words, want string }{
		{`(edc compress "sample f")`, name},
		{`(edc decompress "sample f")`, name},
		{`(edc decompress -o "sample f")`, name},
		{`(edc compress --z)`, "--zstd"},
		{`(edc decompress --z)`, ""},
		{`(edc file "sample f")`, name},
		{`(edc search keyword "sample f")`, name},
		{`(edc pack "sample f")`, name},
		{`(edc history "sample f")`, name},
		{`(edc history overview "sample f")`, name},
		{`(edc find "sample d")`, "sample dir"},
		{`(edc du "sample d")`, "sample dir"},
		{`(edc snapshot --du "sample d")`, "sample dir"},
		{`(edc snapshot --out)`, "--output"},
		{`(edc top --auto)`, "--auto-record"},
		{`(edc top --ret)`, "--retain"},
		{`(edc top ser)`, "serve"},
		{`(edc top serve --tok)`, "--token-file"},
		{`(edc top serve --record-t)`, "--record-top"},
		{`(edc top serve ins)`, "install"},
		{`(edc top serve install --ye)`, "--yes"},
		{`(edc top serve uninstall --dry)`, "--dry-run"},
		{`(edc top --gro)`, "--group"},
		{`(edc top --group web --sin)`, "--since"},
		{`(edc top --group web --lim)`, "--limit"},
		{`(edc top --group web --since 1h --st)`, "--step"},
		{`(edc history --fr)`, "--from"},
		{`(edc history overview --v)`, ""},
		{`(edc history list --au)`, "--auto"},
		{`(edc history prune --v)`, "--vacuum"},
		{`(edc trace i)`, "io"},
		{`(edc trace sh)`, "show"},
		{`(edc trace clickh)`, "clickhouse"},
		{`(edc trace wh)`, "why"},
		{`(edc trace show "sample f")`, name},
		{`(edc trace io --dev)`, "--device"},
		{`(edc trace io --tls)`, ""},
		{`(edc trace why --tls)`, ""},
		{`(edc trace why --ou)`, "--out"},
		{`(edc trace exec --sig)`, "--signal"},
		{`(edc trace clickhouse --http-p)`, "--http-port"},
		{`(edc trace postgres --http-p)`, ""},
		{`(edc pack -- -first.log -s)`, "-second.log"},
		{`(edc compress -- -first.log -s)`, "-second.log"},
		{`(edc decompress -- -first.log -s)`, "-second.log"},
		{`(edc compress -o -- --z)`, "--zstd"},
		{`(edc log --lo)`, "--lock"},
		{`(edc log --no)`, "--no-overlap"},
		{`(edc log --lock "sample f")`, name},
		{`(edc log --lock x -- --no)`, ""},
		{`(edc log --max-s)`, "--max-size"},
		{`(edc log --ke)`, "--keep-files"},
		{`(edc log --restart-d)`, "--restart-delay"},
		{`(edc log --max-r)`, "--max-restarts"},
		{`(edc log --ti)`, "--timeout"},
		{`(edc log --ki)`, "--kill-after"},
		{`(edc log --restart on)`, "on-failure"},
		{`(edc log --stream b)`, "both"},
		{`(edc log --timeout "")`, ""},
		{`(edc log --max-size "")`, ""},
		{`(edc log history --ke)`, "--key"},
		{`(edc history log --ke)`, "--key"},
		{`(edc history log --file "sample f")`, name},
		{`(edc history log ls --ke)`, ""},
		{`(edc top --interval "")`, ""},
		{`(edc top --count "")`, ""},
		{`(edc top --since "")`, ""},
		{`(edc top --process "")`, ""},
		{`(edc top setup --vi)`, ""},
		{`(edc find --js)`, "--json"},
		{`(edc find --json "sample f")`, name},
	} {
		script := renderCompletion(bashCompletion, bashCommandList()) + "\nCOMP_WORDS=" + test.words + "\nCOMP_CWORD=$((${#COMP_WORDS[@]}-1))\n_edc\nprintf '%s\\n' \"${COMPREPLY[@]}\"\n"
		cmd := exec.Command("bash", "-c", script)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil || strings.TrimSuffix(string(out), "\n") != test.want {
			t.Fatalf("%s: got %q, %v, want %q", test.words, out, err, test.want)
		}
	}
}

func TestBashHistoryCompletionHonorsArgumentBoundary(t *testing.T) {
	for _, row := range []struct {
		words      string
		wantOption bool
	}{
		{`(edc log history --f)`, true},
		{`(edc log history --limit 5 --f)`, true},
		{`(edc log history ls --f)`, false},
		{`(edc log history ls -- --f)`, false},
		{`(edc log history -- ls --f)`, false},
	} {
		command := bashCompletion + "\nCOMP_WORDS=" + row.words + "\nCOMP_CWORD=$((${#COMP_WORDS[@]}-1))\n_edc\nprintf '%s\n' \"${COMPREPLY[@]}\"\n"
		output, err := exec.Command("bash", "-c", command).CombinedOutput()
		if err != nil {
			t.Fatalf("completion error: %v: %s", err, output)
		}
		if strings.Contains(string(output), "--failed") != row.wantOption {
			t.Fatalf("completion changed argv boundary for %s: %s", row.words, output)
		}
	}
}

func TestBashWatchCompletionSeparatesHTTPAndFS(t *testing.T) {
	for _, test := range []struct{ words, want, absent string }{
		{`(edc watch f)`, "fs", "--exec"},
		{`(edc watch http --d)`, "--duration", "--dry-run"},
		{`(edc watch fs --e)`, "--exec", "--expect-status"},
		{`(edc watch fs --event c)`, "create", "--exec"},
		{`(edc watch fs --exec --e)`, "", "--exec"},
	} {
		command := bashCompletion + "\nCOMP_WORDS=" + test.words + "\nCOMP_CWORD=$((${#COMP_WORDS[@]}-1))\n_edc\nprintf '%s\n' \"${COMPREPLY[@]}\"\n"
		output, err := exec.Command("bash", "-c", command).CombinedOutput()
		if err != nil {
			t.Fatalf("completion: %v %s", err, output)
		}
		if test.want != "" && !strings.Contains(string(output), test.want) {
			t.Fatalf("%s missing %s: %s", test.words, test.want, output)
		}
		if strings.Contains(string(output), test.absent) {
			t.Fatalf("%s unexpected %s: %s", test.words, test.absent, output)
		}
	}
}

func TestCompletionOffersTracePostgresAndRedis(t *testing.T) {
	for _, protocol := range []string{"postgres", "redis"} {
		start := strings.Index(zshCompletion, "            "+protocol+") _arguments")
		if start < 0 {
			t.Fatalf("zsh trace completion misses %s", protocol)
		}
		line := zshCompletion[start:]
		line = line[:strings.Index(line, "\n")]
		for _, option := range []string{"--side[", "--slow[", "--show-secrets[", "--port[", "--group-by[", "--yes["} {
			if !strings.Contains(line, option) {
				t.Fatalf("zsh trace %s completion misses %q", protocol, option)
			}
		}
		if strings.Contains(line, "--http-port") || strings.Contains(line, "--payload") {
			t.Fatalf("zsh trace %s completion offers an option it rejects: %q", protocol, line)
		}
	}
}

func TestCompletionOffersTraceWhy(t *testing.T) {
	start := strings.Index(zshCompletion, "            why) _arguments")
	if start < 0 {
		t.Fatal("zsh trace completion misses why")
	}
	line := zshCompletion[start:]
	line = line[:strings.Index(line, "\n")]
	for _, option := range []string{"--duration[", "--process[", "--port[", "--with[", "--out["} {
		if !strings.Contains(line, option) {
			t.Fatalf("zsh trace why completion misses %q", option)
		}
	}
	if !strings.Contains(bashCompletion, "--with --out") {
		t.Fatal("trace completion misses the why subcommand or its options")
	}
}

// -r은 watch fs의 --recursive 짧은 이름이다. 두 셸 모두 -r과 --recursive를 함께 제안해야 한다.
func TestCompletionOffersShortRecursiveForWatchFS(t *testing.T) {
	if !strings.Contains(zshCompletion, "'(-r --recursive)'{-r,--recursive}'[") {
		t.Fatal("zsh watch fs completion must offer -r and --recursive together")
	}
	if !strings.Contains(bashCompletion, `compgen -W "-r --recursive --event`) {
		t.Fatal("bash watch fs completion must offer -r")
	}
}

func TestCompletionOffersSmartForWatchFS(t *testing.T) {
	// 옵션이 다른 하위 명령 줄에만 있으면 안 되므로, watch fs를 고르는 줄 안에서 찾는다.
	lineWith := func(script, marker string) string {
		for _, line := range strings.Split(script, "\n") {
			if strings.Contains(line, marker) {
				return line
			}
		}
		return ""
	}
	for name, line := range map[string]string{
		"zsh":  lineWith(zshCompletion, "'1:subcommand:(http fs)'"),
		"bash": lineWith(bashCompletion, `compgen -W "-r --recursive --event`),
	} {
		if line == "" {
			t.Errorf("%s: no watch fs completion line", name)
			continue
		}
		for _, option := range []string{"--smart", "--no-smart"} {
			if !strings.Contains(line, option) {
				t.Errorf("%s watch fs completion line misses %s", name, option)
			}
		}
	}
}

// edc ai는 하위 명령과 옵션을 보이고, agents 뒤에서는 지금 도는 작업의 ID를 edc completion ai-tasks에서 받는다.
func TestCompletionOffersAISubcommands(t *testing.T) {
	for name, script := range map[string]string{"zsh": zshCompletion, "bash": bashCompletion} {
		for _, expected := range []string{"sessions agents hooks statusline", "edc completion ai-tasks", "--follow", "--needs", "install uninstall"} {
			if !strings.Contains(script, expected) {
				t.Errorf("%s completion does not mention %q", name, expected)
			}
		}
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "edc")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\n[ \"$1 $2\" = \"completion ai-tasks\" ] && printf 'b1zokyalg:shell logs\\na6a7881dd:agent review\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ words, want string }{
		{`(edc ai "")`, "agents"},
		{`(edc ai ag)`, "agents"},
		{`(edc ai agents b1)`, "b1zokyalg"},
		{`(edc ai agents a6 -)`, "--follow"},
		{`(edc ai hooks "")`, "install"},
		{`(edc ai sessions --)`, "--needs"},
	} {
		command := "PATH=" + dir + ":$PATH\n" + bashCompletion + "\nCOMP_WORDS=" + row.words + "\nCOMP_CWORD=$((${#COMP_WORDS[@]}-1))\n_edc\nprintf '%s\\n' \"${COMPREPLY[@]}\"\n"
		output, err := exec.Command("bash", "-c", command).CombinedOutput()
		if err != nil {
			t.Fatalf("completion error for %s: %v: %s", row.words, err, output)
		}
		if !strings.Contains(string(output), row.want) {
			t.Errorf("bash completion for %s = %q, want %q", row.words, output, row.want)
		}
	}
	var buffer strings.Builder
	writeCompletionAITasks(&buffer, t.TempDir(), time.Now())
	if buffer.Len() != 0 {
		t.Fatalf("ai-tasks without transcripts = %q", buffer.String())
	}
}

// edc completion ai-tasks는 도는 agent, shell, monitor를 "ID:종류 설명"으로 한 줄씩 쓰고 세션은 쓰지 않는다.
func TestWriteCompletionAITasksListsRunningWork(t *testing.T) {
	claudeDir, outputs := t.TempDir(), t.TempDir()
	now := time.Now()
	output := filepath.Join(outputs, "b1.output")
	testWrite(t, output, "")
	lines := append([]string{testAgentLines[0]}, testShellLaunch("b1", "u1", "run the\ttests", output, now)...)
	testSessionFile(t, claudeDir, "88888888-0000-0000-0000-000000000000", append(lines, testAgentLines[len(testAgentLines)-1]), now)
	var buffer strings.Builder
	writeCompletionAITasks(&buffer, claudeDir, now)
	if got := buffer.String(); got != "b1:shell run the tests\n" {
		t.Fatalf("ai-tasks = %q", got)
	}
}

// _arguments의 값 설명에 콜론을 그대로 쓰면 그 뒤를 동작으로 읽는다. host:port라고 쓰면 Tab을 누를 때 port라는 명령을 실행한다.
func TestZshCompletionValueActionsAreNotCommands(t *testing.T) {
	specs := regexp.MustCompile(`\]:{1,2}((?:\\.|[^:'\\])*):([^':]*)'`).FindAllStringSubmatch(renderCompletion(zshCompletion, zshCommandList()), -1)
	if len(specs) < 20 {
		t.Fatalf("found only %d option values with an action", len(specs))
	}
	for _, spec := range specs {
		if zshActionRunsCommand(spec[2]) {
			t.Errorf("value %q runs the command %q", spec[1], spec[2])
		}
	}
	for action, want := range map[string]bool{"": false, " ": false, "_files": false, "(a b)": false, "{_files}": false, "port": true, " port": true, "  port": true} {
		if got := zshActionRunsCommand(action); got != want {
			t.Errorf("action %q: runs a command %v, want %v", action, got, want)
		}
	}
}

// zshActionRunsCommand는 _arguments가 action을 완성 함수가 아닌 명령으로 실행하는지다. 공백으로 시작하는 action도 그 뒤의 낱말을
// 실행하고, 공백뿐이면 설명만 보여 준다.
func zshActionRunsCommand(action string) bool {
	command := strings.TrimSpace(action)
	return command != "" && !strings.ContainsAny(command[:1], "_({")
}
