package edc

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/build"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const parityUnknownFlag = "--zz-completion-parity"

// parityCommand는 자동 완성을 물어볼 명령 하나다. variants는 같은 명령이 인자에 따라 다른 parser를 고르는 경우의 인자다.
type parityCommand struct {
	words    []string
	variants [][]string
	tail     []string
}

func parityCommands() []parityCommand {
	var commands []parityCommand
	for _, line := range []string{
		"doctor", "dns lookup", "dns compare", "dns config", "tcp expect", "tcp scan", "tls check", "http check",
		"net interfaces", "net route", "net ping", "net trace", "net mtu", "audit", "check", "events",
		"route check", "route switch", "route status", "route rollback", "disk check", "disk grow", "disk detach",
		"change apply", "change status", "change confirm", "change rollback", "top", "top serve", "top serve install",
		"top serve uninstall", "history", "history list", "history top", "history process", "history overview", "history export",
		"history trend", "history growth", "history prune", "history log", "watch http", "watch fs", "info", "view", "cat",
		"grep", "find", "file", "du", "clean", "where", "listen", "svc", "proc", "jobs", "ctr", "changes", "quality", "capture",
		"ai", "ai sessions", "ai agents", "ai history", "snapshot", "report diff", "report join", "log history", "log prune",
		"remote", "tunnel", "tunnel list", "tunnel up", "tunnel test", "tunnel down", "compress", "decompress", "pack",
		"agents print", "agents install", "agents check", "setup remote", "update", "trace http,postgres",
	} {
		commands = append(commands, parityCommand{words: strings.Fields(line)})
	}
	for _, name := range traceSubNames() {
		// 다른 OS의 trace sched와 trace exec는 option을 읽기 전에 끝난다.
		if runtime.GOOS != "linux" && (name == "sched" || name == "exec") {
			continue
		}
		commands = append(commands, parityCommand{words: []string{"trace", name}})
	}
	return append(commands,
		parityCommand{words: []string{"tcp", "check"}, variants: [][]string{nil, {"-w"}, {"--diagnose"}}},
		parityCommand{words: []string{"search"}, variants: [][]string{nil, {"--web"}}},
		parityCommand{words: []string{"log"}, tail: []string{"--", "true"}},
	)
}

// parityOtherPlatform은 이 OS의 명령이 거부하는 option이다. flag 집합은 모든 OS에서 같아서 따로 뺀다.
func parityOtherPlatform(words []string, name string) bool {
	return runtime.GOOS != "darwin" && words[0] == "trace" &&
		(name == "tls-keylog" || name == "tls" && (words[1] == "mysql" || words[1] == "redis"))
}

// parityHiddenAlias는 도움말에 없는 다른 이름이다. 짧은 이름만 알리므로 자동 완성도 제안하지 않는다.
func parityHiddenAlias(words []string, name string) bool {
	return words[0] == "grep" && name == "regex" || words[0] == "pack" && name == "verbose"
}

// parityAccepted는 명령을 모르는 option과 함께 불러, parser가 등록한 option을 읽는다. parser가 그 option에서 멈추므로 명령은
// 실행되지 않는다. sites에는 flag 집합을 만든 소스 위치를 남긴다.
func parityAccepted(t *testing.T, command parityCommand, sites map[string]bool) []string {
	t.Helper()
	names := map[string]bool{}
	variants := command.variants
	if variants == nil {
		variants = [][]string{nil}
	}
	for _, variant := range variants {
		var sets []*flag.FlagSet
		flagSetCreated = func(set *flag.FlagSet) {
			_, file, line, _ := runtime.Caller(2)
			sites[fmt.Sprintf("%s:%d", filepath.Base(file), line)] = true
			sets = append(sets, set)
		}
		args := slices.Concat(command.words, variant, []string{parityUnknownFlag}, command.tail)
		code := Run(args, "test")
		flagSetCreated = nil
		if code != 2 || len(sets) != 1 {
			t.Fatalf("harness: edc %s: exit code %d with %d flag sets, want 2 with 1", strings.Join(args, " "), code, len(sets))
		}
		set := sets[0]
		documented := func(*flag.Flag) bool { return true }
		// trace의 여러 하위 명령은 한 flag 집합을 함께 쓰고 맞지 않는 option을 나중에 거부한다. 하위 명령의 도움말에 있는 것만 받는다.
		if index := slices.IndexFunc(traceSubDocs, func(doc traceSubDoc) bool { return doc.name == command.words[len(command.words)-1] }); command.words[0] == "trace" && index >= 0 {
			documented = func(option *flag.Flag) bool {
				return slices.ContainsFunc(traceSubDocs[index].options, func(name string) bool {
					listed := set.Lookup(name)
					return listed != nil && (listed == option || listed.Value == option.Value)
				})
			}
		}
		set.VisitAll(func(option *flag.Flag) {
			if documented(option) && !parityOtherPlatform(command.words, option.Name) && !parityHiddenAlias(command.words, option.Name) {
				names[parityOptionName(option.Name)] = true
			}
		})
	}
	if strings.Join(command.words, " ") == "tcp check" {
		for name := range tcpCheckShortFlags {
			names[parityOptionName(name)] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

func parityOptionName(name string) string {
	if len(name) == 1 || name == "vv" || name == "vvv" {
		return "-" + name
	}
	return "--" + name
}

// parityUnreached는 소스에 있지만 시험이 지나지 않은 flag 집합의 위치다. parityCommands에 새 명령을 빠뜨리면 여기에 나온다.
func parityUnreached(t *testing.T, sites map[string]bool) []string {
	t.Helper()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.MustCompile(`:?= newFlagSet\(`)
	var unreached []string
	for _, file := range pkg.GoFiles {
		if runtime.GOOS != "darwin" && file == "svc_launchd.go" || runtime.GOOS == "darwin" && file == "svc.go" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for index, line := range strings.Split(string(data), "\n") {
			site := fmt.Sprintf("%s:%d", file, index+1)
			if pattern.MatchString(line) && !sites[site] {
				unreached = append(unreached, site)
			}
		}
	}
	return unreached
}

// parityOffers는 셸 출력에서 질의마다 제안한 option을 읽는다. 출력은 "@N" 줄 뒤에 N번째 질의의 후보가 한 줄에 하나씩 있다.
func parityOffers(t *testing.T, shell, output string, queries int) []map[string]bool {
	t.Helper()
	var offers []map[string]bool
	ended := false
	for _, line := range strings.Split(output, "\n") {
		switch {
		case line == "@end":
			ended = true
		case line == fmt.Sprintf("@%d", len(offers)):
			offers = append(offers, map[string]bool{})
		// zsh는 완성 방법이 없는 인자 자리의 안내문을 띄우면 option을 목록에 보이기만 하고 입력하지 않는다.
		case line == "!blocked" && len(offers) > 0:
			offers[len(offers)-1] = map[string]bool{}
		case strings.HasPrefix(line, "-") && len(offers) > 0:
			name, _, _ := strings.Cut(line, "=")
			offers[len(offers)-1][name] = true
		}
	}
	if !ended || len(offers) != queries {
		t.Fatalf("harness: %s answered %d of %d queries: %q", shell, len(offers), queries, output[max(0, len(output)-500):])
	}
	return offers
}

func parityStubDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "edc"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func parityBash(t *testing.T, queries []string) []map[string]bool {
	t.Helper()
	dir := parityStubDir(t)
	script := renderCompletion(bashCompletion, bashCommandList())
	for index, query := range queries {
		script += fmt.Sprintf("echo @%d\nCOMPREPLY=()\nCOMP_WORDS=(%s)\nCOMP_CWORD=$((${#COMP_WORDS[@]}-1))\n_edc\nprintf '%%s\\n' \"${COMPREPLY[@]}\"\n", index, query)
	}
	path := filepath.Join(dir, "query.bash")
	if err := os.WriteFile(path, []byte(script+"echo @end\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("bash", "--norc", path)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("harness: bash: %v: %s", err, output)
	}
	return parityOffers(t, "bash", string(output), len(queries))
}

// parityZshDriver는 가상 터미널의 대화형 zsh에서 모든 질의를 완성한다. compadd를 감싸 화면 대신 후보 목록을 직접 받는다.
const parityZshDriver = `
zmodload zsh/zpty || exit 9
zpty child "${(q)1} -f -i"
zpty -w child "source ${(q)2}"
integer tries=0
while [[ ! -s $3 || "$(tail -n 1 "$3")" != @end ]]; do
  (( ++tries > 600 )) && exit 8
  while zpty -r -t child discard; do :; done
  sleep 0.05
  [[ -f $2.ready && ! -f $2.sent ]] && { : > $2.sent; zpty -w -n child $'\C-t' }
done
zpty -d child
`

func parityZsh(t *testing.T, zsh, root string, queries []string) []map[string]bool {
	t.Helper()
	dir := parityStubDir(t)
	completion, setup, driver, output := filepath.Join(dir, "completion.zsh"), filepath.Join(dir, "setup.zsh"), filepath.Join(dir, "driver.zsh"), filepath.Join(dir, "output")
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'" }
	// root는 설치하지 않고 풀어 둔 zsh package다. 그때는 module과 함수의 경로를 알려 주어야 한다.
	paths := ""
	if root != "" {
		modules, _ := filepath.Glob(filepath.Join(root, "usr/lib/*/zsh/*"))
		if len(modules) != 1 {
			t.Fatalf("harness: %d zsh module directories under %s", len(modules), root)
		}
		paths = fmt.Sprintf("module_path=(%s)\nfpath=(%s/usr/share/zsh/functions/**/*(N/))\n", quote(modules[0]), quote(root))
	}
	var quoted []string
	for _, query := range queries {
		quoted = append(quoted, "'edc "+strings.TrimPrefix(query, "edc ")+"'")
	}
	script := paths + `setopt no_beep
autoload -Uz compinit && compinit -u -D
source ` + quote(completion) + `
compadd() {
  local -a offered
  builtin compadd -O offered "$@"
  (( ${#offered} )) && print -rl -- $offered >> ` + quote(output) + `
  builtin compadd "$@"
}
parity_complete() {
  _main_complete
  [[ -n $compstate[insert] ]] || print -r -- '!blocked' >> ` + quote(output) + `
  compstate[insert]=
  compstate[list]=
}
zle -C parity-complete complete-word parity_complete
parity_all() {
  local -a queries=(` + strings.Join(quoted, " ") + `)
  integer index
  for (( index = 1; index <= $#queries; index++ )); do
    print -r -- "@$((index - 1))" >> ` + quote(output) + `
    BUFFER=$queries[index] CURSOR=$#BUFFER
    zle parity-complete
  done
  print -r -- @end >> ` + quote(output) + `
  BUFFER=
}
zle -N parity-all parity_all
bindkey '^T' parity-all
parity_ready() { : > ` + quote(setup+".ready") + ` }
zle -N zle-line-init parity_ready
`
	for path, text := range map[string]string{completion: renderCompletion(zshCompletion, zshCommandList()), setup: script, driver: paths + parityZshDriver} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command(zsh, "-f", driver, zsh, setup, output)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "TERM=xterm", "HOME="+dir, "ZDOTDIR="+dir)
	if log, err := command.CombinedOutput(); err != nil {
		partial, _ := os.ReadFile(output)
		t.Fatalf("harness: zsh: %v: %s %q", err, log, partial[max(0, len(partial)-500):])
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	return parityOffers(t, "zsh", string(data), len(queries))
}

// 명령이 받는 option은 두 셸의 자동 완성이 모두 제안해야 한다. script에 낱말이 있는지가 아니라, 그 명령을 친 자리에서 실제
// 셸이 제안하는지 본다. EDC_TEST_ZSH_ROOT는 풀어 둔 zsh package이고, 주면 zsh가 없을 때 건너뛰지 않는다.
func TestCompletionOffersEveryAcceptedOption(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	stdin, stdout, stderr := os.Stdin, os.Stdout, os.Stderr
	restore := func() { os.Stdin, os.Stdout, os.Stderr, flagSetCreated = stdin, stdout, stderr, nil }
	t.Cleanup(restore)
	os.Stdin, os.Stdout, os.Stderr = null, null, null

	commands := parityCommands()
	sites := map[string]bool{}
	var accepted [][]string
	var queries []string
	for _, command := range commands {
		accepted = append(accepted, parityAccepted(t, command, sites))
		queries = append(queries, "edc "+strings.Join(command.words, " ")+" -")
	}
	restore()
	if unreached := parityUnreached(t, sites); len(unreached) > 0 {
		t.Fatalf("harness: no command reaches the flag sets at %s", strings.Join(unreached, ", "))
	}
	// 이 두 명령은 flag 집합 없이 option 하나를 직접 읽는다.
	for words, option := range map[string]string{"alias": "--plain", "shell": "--no-alias"} {
		commands = append(commands, parityCommand{words: []string{words}})
		accepted = append(accepted, []string{option})
		queries = append(queries, "edc "+words+" -")
	}

	offers := map[string][]map[string]bool{"bash": parityBash(t, queries)}
	root := os.Getenv("EDC_TEST_ZSH_ROOT")
	zsh := filepath.Join(root, "usr/bin/zsh")
	if root == "" {
		zsh, err = exec.LookPath("zsh")
	}
	if err == nil {
		offers["zsh"] = parityZsh(t, zsh, root, queries)
	} else {
		t.Log("zsh is not installed; only bash is checked")
	}

	type parityCase struct {
		Shell   string `json:"shell"`
		Command string `json:"command"`
		Option  string `json:"option"`
	}
	var cases, missing []parityCase
	for _, shell := range slices.Sorted(maps.Keys(offers)) {
		for index, command := range commands {
			for _, option := range accepted[index] {
				item := parityCase{shell, strings.Join(command.words, " "), option}
				cases = append(cases, item)
				if !offers[shell][index][option] {
					missing = append(missing, item)
				}
			}
		}
	}
	slices.SortFunc(missing, func(a, b parityCase) int {
		return strings.Compare(a.Shell+" "+a.Command+" "+a.Option, b.Shell+" "+b.Command+" "+b.Option)
	})
	if os.Getenv("EDC_TEST_PARITY_JSON") != "" {
		encoder := json.NewEncoder(os.Stdout)
		for _, item := range cases {
			encoder.Encode(map[string]parityCase{"case": item})
		}
		var counterexample *parityCase
		if len(missing) > 0 {
			counterexample = &missing[0]
		}
		encoder.Encode(map[string]*parityCase{"counterexample": counterexample})
	}
	for _, item := range missing {
		t.Errorf("%s: edc %s does not offer %s", item.Shell, item.Command, item.Option)
	}
}
