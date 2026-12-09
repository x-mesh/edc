package edc

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// updateAfterReplace는 edc update가 바이너리를 바꾼 뒤 부른다. 시험은 실제 service를 건드리지 않게 바꾼다.
var updateAfterReplace = func(target, sudo string) {
	host, err := newTopServeInstallHost()
	if err != nil {
		return
	}
	host.afterUpdate(target, sudo)
}

// afterUpdate는 등록한 serve가 방금 바꾼 target을 실행하면 다시 시작한다. 돌고 있는 process는 옛 파일을 계속 쓰므로,
// 다시 시작하지 않으면 serve만 옛 판으로 남는다. 다시 시작하지 못하면 명령을 안내하고, serve가 없으면 아무것도 쓰지 않는다.
func (host topServeInstallHost) afterUpdate(target, sudo string) {
	if host.goos == "linux" && !host.systemd {
		return
	}
	args, ok := host.serviceArgs()
	if !ok || len(args) == 0 {
		return
	}
	name := topServeServiceName(host)
	binary := args[0]
	if resolved, err := filepath.EvalSymlinks(binary); err == nil {
		binary = resolved
	}
	if binary != target {
		fmt.Fprintln(host.stdout, T("cli.update.serve_other", name, args[0], host.updateCommand(args[0])))
		return
	}
	if !host.running() {
		fmt.Fprintln(host.stdout, T("cli.update.serve_stopped", name))
		return
	}
	err := host.restartService(sudo)
	if err == nil && !host.restarted(args) {
		err = errors.New(T("topserve.install.error.start", name, host.logHint()))
	}
	if err != nil {
		fmt.Fprintln(host.stderr, T("cli.update.serve_restart_failed", name, err, host.restartCommand()))
		return
	}
	fmt.Fprintln(host.stdout, T("cli.update.serve_restarted", name))
}

// restartService는 Linux에서 root가 아니면 sudo -n을 쓴다. update가 방금 sudo를 썼으면 암호를 다시 묻지 않고,
// 그렇지 않으면 암호를 묻는 대신 실패해 안내로 넘어간다. --yes로 돌리는 update가 암호 입력에서 멈추지 않는다.
func (host topServeInstallHost) restartService(sudo string) error {
	if host.goos != "linux" {
		return host.step(launchdTool, "kickstart", "-k", host.launchdTarget())
	}
	if host.euid == 0 {
		return host.step("systemctl", "restart", topServeUnitName)
	}
	if sudo == "" {
		path, ok := captureFirstExecutable(captureSudoPaths)
		if !ok {
			return errors.New(T("topserve.install.error.root"))
		}
		sudo = path
	}
	return host.step(sudo, "-n", "systemctl", "restart", topServeUnitName)
}

// restarted는 다시 시작한 serve가 돌고 port가 열렸는지 본다. listen 주소를 모르면 service 상태만 본다.
func (host topServeInstallHost) restarted(args []string) bool {
	for index, arg := range args[:len(args)-1] {
		if arg == "--listen" {
			if address, err := topServeLocalAddress(args[index+1]); err == nil {
				return host.waitStarted(address)
			}
		}
	}
	host.sleep(topServeStartSettle)
	return host.running()
}

func (host topServeInstallHost) restartCommand() string {
	if host.goos != "linux" {
		return "launchctl kickstart -k " + host.launchdTarget()
	}
	if host.euid == 0 {
		return "systemctl restart " + topServeUnitName
	}
	return "sudo systemctl restart " + topServeUnitName
}

// updateCommand는 복사해 바로 실행할 명령이다. 경로에 공백이나 셸 문자가 있으면 따옴표로 감싼다.
func (host topServeInstallHost) updateCommand(binary string) string {
	command := quoteLocalShellWord(binary) + " update"
	if host.goos == "linux" && host.euid != 0 {
		return "sudo " + command
	}
	return command
}

// serviceArgs는 install이 쓴 unit의 ExecStart나 plist의 ProgramArguments를 읽는다. 파일이 없으면 serve를 등록하지 않은 것이다.
func (host topServeInstallHost) serviceArgs() ([]string, bool) {
	if host.servicePath == "" {
		return nil, false
	}
	content, err := os.ReadFile(host.servicePath)
	if err != nil {
		return nil, false
	}
	if host.goos == "darwin" {
		return topServePlistArgs(content)
	}
	for _, line := range strings.Split(string(content), "\n") {
		if rest, found := strings.CutPrefix(line, "ExecStart="); found {
			return topServeUnitArgs(rest)
		}
	}
	return nil, false
}

// topServeUnitArgs는 topServeUnit이 따옴표로 감싼 인자를 되돌린다. \와 \"를 풀고, systemd용으로 겹친 %와 $를 하나로 줄인다.
func topServeUnitArgs(line string) ([]string, bool) {
	var args []string
	unescape := strings.NewReplacer("%%", "%", "$$", "$")
	for line = strings.TrimSpace(line); line != ""; line = strings.TrimSpace(line) {
		if line[0] != '"' {
			return nil, false
		}
		var arg strings.Builder
		closed := false
		index := 1
		for ; index < len(line); index++ {
			switch character := line[index]; {
			case character == '\\' && index+1 < len(line):
				index++
				arg.WriteByte(line[index])
			case character == '"':
				closed = true
			default:
				arg.WriteByte(character)
			}
			if closed {
				break
			}
		}
		if !closed {
			return nil, false
		}
		args = append(args, unescape.Replace(arg.String()))
		line = line[index+1:]
	}
	return args, len(args) > 0
}

// topServePlistArgs는 plist에서 ProgramArguments 다음 array의 string을 차례로 읽는다.
func topServePlistArgs(content []byte) ([]string, bool) {
	var plist struct {
		Dict struct {
			Items []struct {
				XMLName xml.Name
				Text    string   `xml:",chardata"`
				Strings []string `xml:"string"`
			} `xml:",any"`
		} `xml:"dict"`
	}
	if xml.Unmarshal(content, &plist) != nil {
		return nil, false
	}
	items := plist.Dict.Items
	for index, item := range items[:max(0, len(items)-1)] {
		if item.XMLName.Local == "key" && strings.TrimSpace(item.Text) == "ProgramArguments" && items[index+1].XMLName.Local == "array" {
			return items[index+1].Strings, len(items[index+1].Strings) > 0
		}
	}
	return nil, false
}
