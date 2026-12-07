package edc

import (
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	agentsUsage        = "edc agents <print|install|check> [--local] [--file PATH] [--dry-run] [--json]"
	agentsBlockVersion = 3
	agentsBeginPrefix  = "<!-- edc:agents:begin v"
	agentsEnd          = "<!-- edc:agents:end -->"
)

// agentsBlockBody는 AI 에이전트가 읽을 지침이다. 검색, 진단, 에이전트 세션 분석(edc ai history) 세 절의 문장은 각 명령의 도움말과 동작을 따른다.
// 내용을 바꾸면 agentsBlockVersion을 올려 check가 예전 블록을 drift로 알리게 한다.
//
//go:embed agents_block.md
var agentsBlockBody string

func agentsBlock() string {
	return fmt.Sprintf("%s%d — managed by `edc agents install`; edit outside this block -->\n%s\n%s\n", agentsBeginPrefix, agentsBlockVersion, strings.TrimRight(agentsBlockBody, "\n"), agentsEnd)
}

type agentsOptions struct {
	local  bool
	files  []string
	dryRun bool
	json   bool
}

// agentsTarget은 블록을 넣을 지침 파일이다. skip이 있으면 그 이유로 건너뛴다.
type agentsTarget struct {
	Path   string `json:"path"`
	State  string `json:"state"`
	Have   int    `json:"version,omitempty"`
	Want   int    `json:"want"`
	Reason string `json:"reason,omitempty"`
}

func runAgents(args []string) int {
	return runAgentsWithIO(args, os.Stdout, os.Stderr)
}

func runAgentsWithIO(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		printCommandHelp(stdout, "agents")
		return 0
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, T("cli.usage", agentsUsage))
		return 2
	}
	command := args[0]
	options, err := parseAgentsOptions(command, args[1:], stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printCommandHelp(stdout, "agents")
			return 0
		}
		fmt.Fprintln(stderr, err)
		return 2
	}
	switch command {
	case "print":
		if _, err := io.WriteString(stdout, agentsBlock()); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	case "install":
		return runAgentsInstall(options, stdout, stderr)
	default:
		return runAgentsCheck(options, stdout, stderr)
	}
}

func parseAgentsOptions(command string, args []string, stderr io.Writer) (agentsOptions, error) {
	var options agentsOptions
	usage := errors.New(T("cli.usage", agentsUsage))
	if command != "print" && command != "install" && command != "check" {
		return options, usage
	}
	set := newFlagSet("agents " + command)
	set.SetOutput(stderr)
	if command != "print" {
		set.BoolVar(&options.local, "local", false, T("command.agents.option.local"))
		set.Func("file", T("command.agents.option.file"), func(value string) error {
			options.files = append(options.files, value)
			return nil
		})
	}
	if command == "install" {
		set.BoolVar(&options.dryRun, "dry-run", false, T("command.agents.option.dry_run"))
	}
	if command == "check" {
		set.BoolVar(&options.json, "json", false, T("command.agents.option.json"))
	}
	if err := set.Parse(args); err != nil {
		return options, err
	}
	if set.NArg() != 0 || options.local && len(options.files) > 0 {
		return options, usage
	}
	return options, nil
}

// agentsTargets는 --file, --local, 기본 전역 파일 순서로 대상을 고른다.
// 전역 파일은 그 에이전트의 설정 디렉터리가 있을 때만 쓴다. 설치하지 않은 에이전트의 디렉터리를 만들지 않기 위해서다.
func agentsTargets(options agentsOptions) ([]agentsTarget, error) {
	var targets []agentsTarget
	switch {
	case len(options.files) > 0:
		for _, path := range options.files {
			targets = append(targets, agentsTarget{Path: path})
		}
	case options.local:
		root, err := agentsRepositoryRoot()
		if err != nil {
			return nil, err
		}
		claude := filepath.Join(root, "CLAUDE.md")
		target := agentsTarget{Path: claude}
		if agentsImportsAgentsFile(claude) {
			// CLAUDE.md가 @AGENTS.md로 AGENTS.md를 읽으면 블록을 두 번 넣지 않는다.
			target.State, target.Reason = "skipped", T("command.agents.imports_agents")
		}
		targets = append(targets, target, agentsTarget{Path: filepath.Join(root, "AGENTS.md")})
	default:
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		for _, path := range []string{filepath.Join(home, ".claude", "CLAUDE.md"), filepath.Join(home, ".codex", "AGENTS.md")} {
			target := agentsTarget{Path: path}
			info, err := os.Stat(filepath.Dir(path))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err != nil || !info.IsDir() {
				target.State, target.Reason = "skipped", T("command.agents.no_agent_dir", filepath.Dir(path))
			}
			targets = append(targets, target)
		}
	}
	for i := range targets {
		targets[i].Want = agentsBlockVersion
	}
	return targets, nil
}

// agentsRepositoryRoot는 현재 디렉터리에서 위로 .git을 찾는다. 없으면 현재 디렉터리다.
func agentsRepositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for current := dir; ; {
		if _, err := os.Stat(filepath.Join(current, ".git")); err == nil {
			return current, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return dir, nil
		}
		current = parent
	}
}

func agentsImportsAgentsFile(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "@AGENTS.md" {
			return true
		}
	}
	return false
}

// agentsFindBlock은 블록의 시작과 끝 위치와 버전을 찾는다. 블록이 없으면 found가 false다.
// 표시가 짝이 맞지 않거나 둘 이상이면 어느 것을 바꿀지 알 수 없어 오류다.
func agentsFindBlock(text string) (start, end, version int, found bool, err error) {
	begins, ends := strings.Count(text, agentsBeginPrefix), strings.Count(text, agentsEnd)
	if begins == 0 && ends == 0 {
		return 0, 0, 0, false, nil
	}
	start, endMarker := strings.Index(text, agentsBeginPrefix), strings.Index(text, agentsEnd)
	if begins != 1 || ends != 1 || endMarker < start {
		return 0, 0, 0, false, errors.New(T("command.agents.malformed"))
	}
	digits := text[start+len(agentsBeginPrefix):]
	if cut := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); cut >= 0 {
		digits = digits[:cut]
	}
	version, err = strconv.Atoi(digits)
	if err != nil {
		return 0, 0, 0, false, errors.New(T("command.agents.malformed"))
	}
	end = endMarker + len(agentsEnd)
	if end < len(text) && text[end] == '\n' {
		end++
	}
	return start, end, version, true, nil
}

// agentsInspect는 파일 하나의 상태를 정한다. ok는 지금 블록과 글자까지 같다는 뜻이다.
func agentsInspect(target *agentsTarget) (string, error) {
	data, err := os.ReadFile(target.Path)
	if errors.Is(err, os.ErrNotExist) {
		target.State, target.Reason = "absent", T("command.agents.file_missing")
		return "", nil
	}
	if err != nil {
		return "", err
	}
	text := string(data)
	start, end, version, found, err := agentsFindBlock(text)
	switch {
	case err != nil:
		target.State, target.Reason = "malformed", err.Error()
	case !found:
		target.State, target.Reason = "absent", T("command.agents.block_missing")
	case text[start:end] == agentsBlock():
		target.State, target.Have = "ok", version
	default:
		target.State, target.Have = "drift", version
		if version == agentsBlockVersion {
			target.Reason = T("command.agents.edited")
		}
	}
	return text, nil
}

func runAgentsCheck(options agentsOptions, stdout, stderr io.Writer) int {
	targets, err := agentsTargets(options)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	code := 0
	for i := range targets {
		if targets[i].State == "skipped" {
			continue
		}
		if _, err := agentsInspect(&targets[i]); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if targets[i].State != "ok" {
			code = 1
		}
	}
	if options.json {
		if err := json.NewEncoder(stdout).Encode(struct {
			SchemaVersion int            `json:"schema_version"`
			Files         []agentsTarget `json:"files"`
		}{1, targets}); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return code
	}
	for _, target := range targets {
		agentsPrintTarget(stdout, target)
	}
	if code != 0 {
		fmt.Fprintln(stdout, T("command.agents.fix", agentsFixCommand(options)))
	}
	return code
}

func agentsFixCommand(options agentsOptions) string {
	command := "edc agents install"
	if options.local {
		command += " --local"
	}
	for _, path := range options.files {
		command += " --file " + quoteLocalShellWord(path)
	}
	return command
}

func agentsPrintTarget(w io.Writer, target agentsTarget) {
	line := target.State + "\t" + target.Path
	if target.Have > 0 && target.State != "ok" {
		line += "\t" + T("command.agents.versions", target.Have, target.Want)
	}
	if target.Reason != "" {
		line += "\t" + target.Reason
	}
	fmt.Fprintln(w, line)
}

func runAgentsInstall(options agentsOptions, stdout, stderr io.Writer) int {
	targets, err := agentsTargets(options)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	code := 0
	for _, target := range targets {
		if target.State == "skipped" {
			agentsPrintTarget(stdout, target)
			continue
		}
		state, err := agentsInstallFile(target, options.dryRun)
		if err != nil {
			fmt.Fprintln(stderr, T("command.agents.failed", target.Path, err))
			code = 2
			continue
		}
		fmt.Fprintf(stdout, "%s\t%s\n", state, target.Path)
	}
	return code
}

// agentsInstallFile은 블록 밖의 글자를 그대로 두고 블록만 넣거나 바꾼다. 파일은 임시 파일에 쓴 뒤 바꿔 끼운다.
func agentsInstallFile(target agentsTarget, dryRun bool) (string, error) {
	text, err := agentsInspect(&target)
	if err != nil {
		return "", err
	}
	var next, state string
	switch target.State {
	case "ok":
		return T("command.agents.unchanged"), nil
	case "malformed":
		return "", errors.New(target.Reason)
	case "drift":
		start, end, _, _, _ := agentsFindBlock(text)
		next, state = text[:start]+agentsBlock()+text[end:], T("command.agents.updated")
	default:
		separator := ""
		if text != "" {
			separator = "\n"
			if !strings.HasSuffix(text, "\n") {
				separator = "\n\n"
			}
		}
		next, state = text+separator+agentsBlock(), T("command.agents.installed")
	}
	if dryRun {
		return T("command.agents.would", state), nil
	}
	// 지침 파일을 dotfiles 저장소에 심볼릭 링크로 두는 경우가 있다. 링크를 일반 파일로 바꾸지 않도록 링크 대상에 쓴다.
	path := target.Path
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if path, err = filepath.EvalSymlinks(path); err != nil {
			return "", err
		}
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".edc-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.WriteString(next); err != nil {
		temp.Close()
		return "", err
	}
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return "", err
	}
	if err := temp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return "", err
	}
	return state, nil
}
