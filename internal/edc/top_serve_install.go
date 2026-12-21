package edc

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	topServeUnitName     = "edc-top-serve.service"
	topServeLaunchdLabel = "org.x-mesh.edc.top-serve"
	topServeInstallDB    = "top.db"
	topServeTokenBytes   = 32
	// topServeStartWait는 service를 켠 뒤 port가 열리기를 기다리는 시간이다. token과 port 오류는 시작하자마자 드러난다.
	topServeStartWait   = 5 * time.Second
	topServeStartSettle = time.Second
	topServeStartPoll   = 250 * time.Millisecond
	topServeStepTimeout = 30 * time.Second
)

// topServeInstallHost는 install이 손대는 host다. 테스트는 경로와 명령을 바꿔 실제 service를 건드리지 않는다.
type topServeInstallHost struct {
	goos       string
	euid, uid  int
	executable string
	systemd    bool
	// servicePath는 unit 또는 plist 파일, stateDir은 기본 기록 DB의 디렉터리, logPath는 launchd가 출력을 쓰는 파일이다.
	servicePath, stateDir, logPath string
	run                            func(ctx context.Context, name string, args ...string) (string, error)
	confirm                        func(detail, question string) (bool, error)
	dial                           func(address string) error
	sleep                          func(time.Duration)
	stdout, stderr                 io.Writer
	// remote는 --group이 원격 호스트에 닿는 동작이다.
	remote topServeGroupRemote
}

func newTopServeInstallHost() (topServeInstallHost, error) {
	executable, err := os.Executable()
	if err != nil {
		return topServeInstallHost{}, err
	}
	home, _ := os.UserHomeDir()
	host := topServeInstallHost{goos: runtime.GOOS, euid: os.Geteuid(), uid: os.Getuid(), executable: executable, systemd: topServeSystemd(),
		run: commandOutput, confirm: topServeTerminalConfirm, sleep: time.Sleep, stdout: os.Stdout, stderr: os.Stderr, remote: newTopServeGroupRemote(),
		dial: func(address string) error {
			connection, err := net.DialTimeout("tcp", address, time.Second)
			if err == nil {
				connection.Close()
			}
			return err
		}}
	return host, host.setPaths(home)
}

// setPaths는 OS별 파일 위치를 정한다. macOS의 LaunchAgent는 사용자의 홈 아래에 두므로 홈을 모르면 멈춘다.
// 상대 경로로 이어 가면 install한 디렉터리 아래에 쓰게 된다.
func (host *topServeInstallHost) setPaths(home string) error {
	switch host.goos {
	case "linux":
		host.servicePath, host.stateDir = "/etc/systemd/system/"+topServeUnitName, "/var/lib/edc"
	case "darwin":
		if !filepath.IsAbs(home) {
			return fmt.Errorf("%s", T("topserve.install.error.home"))
		}
		host.servicePath = filepath.Join(home, "Library", "LaunchAgents", topServeLaunchdLabel+".plist")
		host.stateDir = filepath.Join(home, "Library", "Application Support", "edc")
		host.logPath = filepath.Join(home, "Library", "Logs", "edc", "top-serve.log")
	}
	return nil
}

func topServeTerminalConfirm(detail, question string) (bool, error) {
	fmt.Fprintln(os.Stdout, detail)
	return confirm(os.Stdin, os.Stdout, question+" [y/N] ", false), nil
}

// topServeServiceFlags는 install과 uninstall이 serve 옵션 위에 더하는 option이다. serve 자체는 이 option을 받지 않는다.
func topServeServiceFlags(set *flag.FlagSet) (dryRun, yes *bool) {
	dryRun = set.Bool("dry-run", false, T("topserve.install.option.dry_run"))
	set.BoolVar(dryRun, "n", false, T("topserve.install.option.dry_run"))
	yes = set.Bool("yes", false, T("topserve.install.option.yes"))
	return dryRun, yes
}

// checkHost는 OS와 권한을 본다. Linux는 root로 system unit을, macOS는 로그인한 사용자로 LaunchAgent를 등록한다.
func (host topServeInstallHost) check(dryRun bool) int {
	switch host.goos {
	case "linux":
		if !host.systemd {
			fmt.Fprintln(host.stderr, T("topserve.install.error.no_systemd"))
			return 2
		}
		// 내부에서 sudo를 붙이지 않는다. -n은 아무것도 바꾸지 않으므로 root 없이도 계획을 볼 수 있다.
		if host.euid != 0 && !dryRun {
			fmt.Fprintln(host.stderr, T("topserve.install.error.root"))
			return 3
		}
	case "darwin":
		if host.euid == 0 {
			fmt.Fprintln(host.stderr, T("topserve.install.error.darwin_root"))
			return 3
		}
	default:
		fmt.Fprintln(host.stderr, T("topserve.install.error.unsupported"))
		return 2
	}
	return 0
}

func (host topServeInstallHost) launchdTarget() string {
	return fmt.Sprintf("gui/%d/%s", host.uid, topServeLaunchdLabel)
}

func (host topServeInstallHost) step(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), topServeStepTimeout)
	defer cancel()
	output, err := host.run(ctx, name, args...)
	if err != nil {
		return fmt.Errorf("%s", T("topserve.install.error.step", name+" "+strings.Join(args, " "), strings.TrimSpace(output+" "+err.Error())))
	}
	return nil
}

func (host topServeInstallHost) output(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), topServeStepTimeout)
	defer cancel()
	return host.run(ctx, name, args...)
}

func (host topServeInstallHost) launchdLoaded() bool {
	_, err := host.output(launchdTool, "print", host.launchdTarget())
	return err == nil
}

// launchdUnload는 bootout이 끝나기를 기다린다. job이 아직 내려가는 중에 bootstrap하면 launchd가 거절한다.
func (host topServeInstallHost) launchdUnload() error {
	if !host.launchdLoaded() {
		return nil
	}
	if err := host.step(launchdTool, "bootout", host.launchdTarget()); err != nil {
		return err
	}
	for waited := time.Duration(0); waited < topServeStartWait; waited += topServeStartPoll {
		if !host.launchdLoaded() {
			return nil
		}
		host.sleep(topServeStartPoll)
	}
	return fmt.Errorf("%s", T("topserve.install.error.unload", host.launchdTarget()))
}

func (host topServeInstallHost) running() bool {
	if host.goos == "linux" {
		state, err := host.output("systemctl", "show", "-p", "ActiveState", "--value", topServeUnitName)
		return err == nil && strings.TrimSpace(state) == "active"
	}
	state, err := host.output(launchdTool, "print", host.launchdTarget())
	return err == nil && strings.Contains(state, "state = running")
}

// waitStarted는 service가 돌고 port가 열릴 때까지 본다. 시작 명령은 serve가 곧바로 끝나도 성공하므로 그것만으로는 모른다.
func (host topServeInstallHost) waitStarted(address string) bool {
	host.sleep(topServeStartSettle)
	for waited := time.Duration(0); waited < topServeStartWait; waited += topServeStartPoll {
		if !host.running() {
			return false
		}
		if host.dial(address) == nil {
			return true
		}
		host.sleep(topServeStartPoll)
	}
	return false
}

func (host topServeInstallHost) logHint() string {
	if host.goos == "linux" {
		return "journalctl -u " + topServeUnitName
	}
	return host.logPath
}

func (host topServeInstallHost) stepsText(install bool) string {
	if host.goos == "linux" {
		if install {
			return "systemctl daemon-reload; systemctl enable " + topServeUnitName + "; systemctl restart " + topServeUnitName
		}
		return "systemctl disable --now " + topServeUnitName + "; rm " + host.servicePath + "; systemctl daemon-reload"
	}
	if install {
		return "launchctl bootout " + host.launchdTarget() + "; launchctl bootstrap " + fmt.Sprintf("gui/%d", host.uid) + " " + host.servicePath
	}
	return "launchctl bootout " + host.launchdTarget() + "; rm " + host.servicePath
}

// topServeLocalAddress는 listen 주소에 이 host에서 닿는 주소다. 모든 interface를 받으면 loopback으로 묻는다.
func topServeLocalAddress(listen string) (string, error) {
	hostPart, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	// port 0은 serve가 고른 port를 install이 알 수 없어, 시작했는지 확인하지 못한다.
	if number, err := strconv.Atoi(port); err == nil && number == 0 {
		return "", fmt.Errorf("%s", T("topserve.install.error.port"))
	}
	ip := net.ParseIP(hostPart)
	if hostPart == "" || (ip != nil && ip.IsUnspecified()) {
		hostPart = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			hostPart = "::1"
		}
	}
	return net.JoinHostPort(hostPart, port), nil
}

// topServeServiceArgs는 service가 실행할 명령이다. service는 install한 곳의 작업 디렉터리와 HOME을 모르므로 경로는 모두 절대 경로다.
func topServeServiceArgs(executable string, options *topServeFlags, given map[string]bool, set *flag.FlagSet) ([]string, error) {
	args := []string{executable, "top", "serve", "--listen", options.listen, "--token-file", options.tokenFile, "--write", options.write}
	for _, name := range []string{"name", "interval", "tls-cert", "tls-key", "record-interval", "record-top", "retain"} {
		if given[name] {
			args = append(args, "--"+name, set.Lookup(name).Value.String())
		}
	}
	for _, arg := range args {
		for _, character := range arg {
			if character < ' ' || character == 0x7f {
				return nil, fmt.Errorf("%s", T("topserve.install.error.value", arg))
			}
		}
	}
	return args, nil
}

// topServeUnit은 systemd unit이다. 2는 옵션과 token 오류라 다시 시작해도 같은 오류로 끝나므로 재시작하지 않는다.
func topServeUnit(args []string) string {
	quoted := make([]string, len(args))
	for index, arg := range args {
		// systemd는 따옴표 안에서도 %를 specifier로, $를 환경 변수로 읽는다.
		escaped := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "%", "%%", "$", "$$").Replace(arg)
		quoted[index] = "\"" + escaped + "\""
	}
	return "[Unit]\nDescription=edc top serve\nWants=network-online.target\nAfter=network-online.target\n\n[Service]\nExecStart=" +
		strings.Join(quoted, " ") + "\nRestart=on-failure\nRestartSec=5\nRestartPreventExitStatus=2\n\n[Install]\nWantedBy=multi-user.target\n"
}

func topServePlist(args []string, logPath string) string {
	var buffer bytes.Buffer
	text := func(value string) string {
		var escaped bytes.Buffer
		xml.EscapeText(&escaped, []byte(value))
		return escaped.String()
	}
	buffer.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\">\n<dict>\n")
	buffer.WriteString("\t<key>Label</key>\n\t<string>" + topServeLaunchdLabel + "</string>\n\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, arg := range args {
		buffer.WriteString("\t\t<string>" + text(arg) + "</string>\n")
	}
	buffer.WriteString("\t</array>\n\t<key>RunAtLoad</key>\n\t<true/>\n\t<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	buffer.WriteString("\t<key>ThrottleInterval</key>\n\t<integer>10</integer>\n")
	buffer.WriteString("\t<key>StandardOutPath</key>\n\t<string>" + text(logPath) + "</string>\n\t<key>StandardErrorPath</key>\n\t<string>" + text(logPath) + "</string>\n")
	buffer.WriteString("</dict>\n</plist>\n")
	return buffer.String()
}

func createTopServeToken(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	secret := make([]byte, topServeTokenBytes)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(base64.RawURLEncoding.EncodeToString(secret) + "\n")
	return errors.Join(err, file.Close())
}

func absolutePaths(paths ...*string) error {
	for _, path := range paths {
		if *path == "" {
			continue
		}
		absolute, err := filepath.Abs(*path)
		if err != nil {
			return err
		}
		*path = absolute
	}
	return nil
}

func runTopServeInstall(args []string, host topServeInstallHost) int {
	set, options := newTopServeFlagSet()
	set.SetOutput(host.stderr)
	dryRun, yes := topServeServiceFlags(set)
	groupFlags := addTopServeGroupFlags(set)
	args, defaultWrite := normalizeTopWriteArgs(args, set)
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(host.stderr, T("topserve.install.usage"))
		return 2
	}
	// --group은 이 머신이 아니라 원격 호스트에 설치하므로 이 머신의 OS와 권한 검사보다 먼저 가른다.
	if groupFlags.group != "" {
		return runTopServeInstallGroup(set, options, groupFlags, *dryRun, *yes, host)
	}
	if groupFlags.hosts != "" || groupFlags.inventory != "" {
		fmt.Fprintln(host.stderr, T("topserve.install.group.error.needs_group"))
		return 2
	}
	if code := host.check(*dryRun); code != 0 {
		return code
	}
	// 등록한 serve는 늘 기록한다. -w에 경로가 없으면 OS별 기본 DB를 쓴다.
	if options.write == "" || defaultWrite {
		options.write = filepath.Join(host.stateDir, topServeInstallDB)
	}
	settings, ok := checkTopServeOptions(set, options, options.write)
	if !ok {
		return 2
	}
	if err := absolutePaths(&options.tokenFile, &options.write, &options.tlsCert, &options.tlsKey); err != nil {
		fmt.Fprintln(host.stderr, err)
		return 2
	}
	address, err := topServeLocalAddress(options.listen)
	if err != nil {
		fmt.Fprintln(host.stderr, err)
		return 2
	}
	_, err = readTopServeToken(options.tokenFile)
	createToken := errors.Is(err, fs.ErrNotExist)
	if err != nil && !createToken {
		fmt.Fprintln(host.stderr, err)
		return 2
	}
	serviceArgs, err := topServeServiceArgs(host.executable, options, settings.given, set)
	if err != nil {
		fmt.Fprintln(host.stderr, err)
		return 2
	}
	content := topServeUnit(serviceArgs)
	if host.goos == "darwin" {
		content = topServePlist(serviceArgs, host.logPath)
		// ssh로만 들어온 Mac에는 사용자의 gui domain이 없다. 파일을 쓰기 전에 알린다.
		if _, err := host.output(launchdTool, "print", fmt.Sprintf("gui/%d", host.uid)); err != nil {
			fmt.Fprintln(host.stderr, T("topserve.install.error.gui", host.uid))
			return 1
		}
	}
	detail := []string{T("topserve.install.detail.binary", host.executable), T("topserve.install.detail.file", host.servicePath), "", content}
	if createToken {
		detail = append(detail, T("topserve.install.detail.token_new", options.tokenFile))
	} else {
		detail = append(detail, T("topserve.install.detail.token_keep", options.tokenFile))
	}
	detail = append(detail, T("topserve.install.detail.records", options.write), T("topserve.install.detail.steps", host.stepsText(true)))
	if options.tlsCert == "" {
		detail = append(detail, T("topserve.plaintext"))
	}
	detail = append(detail, T("topserve.install.detail.group"))
	if *dryRun {
		fmt.Fprintln(host.stdout, strings.Join(detail, "\n"))
		return 0
	}
	if !*yes {
		confirmed, err := host.confirm(strings.Join(detail, "\n"), T("topserve.install.question", topServeServiceName(host)))
		if err != nil {
			fmt.Fprintln(host.stderr, err)
			return 1
		}
		if !confirmed {
			fmt.Fprintln(host.stderr, T("topserve.install.cancelled"))
			return 4
		}
	}
	if err := host.install(content, options.write, options.tokenFile, createToken); err != nil {
		fmt.Fprintln(host.stderr, err)
		return 1
	}
	if createToken {
		fmt.Fprintln(host.stdout, T("topserve.install.token_created", options.tokenFile))
	}
	if !host.waitStarted(address) {
		fmt.Fprintln(host.stderr, T("topserve.install.error.start", topServeServiceName(host), host.logHint()))
		return 1
	}
	fmt.Fprintln(host.stdout, T("topserve.install.done", topServeServiceName(host), options.listen, options.write))
	return 0
}

func topServeServiceName(host topServeInstallHost) string {
	if host.goos == "linux" {
		return topServeUnitName
	}
	return topServeLaunchdLabel
}

// install은 확인을 받은 뒤에만 부른다. serve는 -w에 경로를 주면 디렉터리를 만들지 않으므로 여기서 만든다.
func (host topServeInstallHost) install(content, write, tokenFile string, createToken bool) error {
	if err := os.MkdirAll(filepath.Dir(write), 0o700); err != nil {
		return err
	}
	if createToken {
		if err := createTopServeToken(tokenFile); err != nil {
			return err
		}
	}
	if host.goos == "darwin" {
		if err := os.MkdirAll(filepath.Dir(host.logPath), 0o700); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(host.servicePath), 0o755); err != nil {
			return err
		}
	}
	if err := writeFileAtomic(host.servicePath, []byte(content), 0o644); err != nil {
		return err
	}
	if host.goos == "linux" {
		// 이미 돌고 있으면 enable --now는 바뀐 unit을 읽지 않으므로 restart한다.
		for _, args := range [][]string{{"daemon-reload"}, {"enable", topServeUnitName}, {"restart", topServeUnitName}} {
			if err := host.step("systemctl", args...); err != nil {
				return err
			}
		}
		return nil
	}
	if err := host.launchdUnload(); err != nil {
		return err
	}
	return host.step(launchdTool, "bootstrap", fmt.Sprintf("gui/%d", host.uid), host.servicePath)
}

func runTopServeUninstall(args []string, host topServeInstallHost) int {
	set := newFlagSet("top serve uninstall")
	set.SetOutput(host.stderr)
	dryRun, yes := topServeServiceFlags(set)
	if err := set.Parse(args); err != nil {
		return 2
	}
	if set.NArg() != 0 {
		fmt.Fprintln(host.stderr, T("topserve.uninstall.usage"))
		return 2
	}
	if code := host.check(*dryRun); code != 0 {
		return code
	}
	if _, err := os.Lstat(host.servicePath); errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(host.stdout, T("topserve.uninstall.none", topServeServiceName(host)))
		return 0
	}
	detail := strings.Join([]string{T("topserve.install.detail.file", host.servicePath), T("topserve.install.detail.steps", host.stepsText(false)), T("topserve.uninstall.kept")}, "\n")
	if *dryRun {
		fmt.Fprintln(host.stdout, detail)
		return 0
	}
	if !*yes {
		confirmed, err := host.confirm(detail, T("topserve.uninstall.question", topServeServiceName(host)))
		if err != nil {
			fmt.Fprintln(host.stderr, err)
			return 1
		}
		if !confirmed {
			fmt.Fprintln(host.stderr, T("topserve.install.cancelled"))
			return 4
		}
	}
	if err := host.uninstall(); err != nil {
		fmt.Fprintln(host.stderr, err)
		return 1
	}
	fmt.Fprintln(host.stdout, T("topserve.uninstall.done", topServeServiceName(host)))
	return 0
}

func (host topServeInstallHost) uninstall() error {
	if host.goos == "linux" {
		if err := host.step("systemctl", "disable", "--now", topServeUnitName); err != nil {
			return err
		}
		if err := os.Remove(host.servicePath); err != nil {
			return err
		}
		return host.step("systemctl", "daemon-reload")
	}
	if err := host.launchdUnload(); err != nil {
		return err
	}
	return os.Remove(host.servicePath)
}
