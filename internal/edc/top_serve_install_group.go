package edc

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// edc top serve install --group은 이 머신에서 inventory group의 호스트마다 원격 edc로 serve를 설치한다.
// 호스트마다 원격 edc와 설정 디렉터리를 찾고, 이 머신의 token을 그 디렉터리에 올린 뒤, 원격에서 install --yes를 실행하고,
// 이 머신의 token으로 /v1/sample을 읽어 확인한다. Linux와 macOS 중 무엇으로 설치할지는 원격 edc가 정한다.

const (
	// topServeGroupMinVersion은 top serve install이 처음 들어간 edc다. 그보다 오래된 edc에는 token을 올리지 않는다.
	topServeGroupMinVersion     = "0.109.0"
	topServeGroupProbeTimeout   = 30 * time.Second
	topServeGroupUploadTimeout  = 30 * time.Second
	topServeGroupInstallTimeout = 2 * time.Minute
	topServeGroupFetchTimeout   = 5 * time.Second
	// install은 port가 열릴 때까지 기다리지만 첫 sample은 그 뒤에 나온다. 그동안 503(not_ready)이 올 수 있다.
	topServeGroupVerifyWait = 10 * time.Second
	topServeGroupVerifyPoll = 500 * time.Millisecond
)

const (
	topServeGroupActionInstall = "install"
	topServeGroupActionSkip    = "skip"
	topServeGroupActionBlocked = "blocked"
	topServeGroupFailed        = "failed"
)

// topServeGroupRemote는 원격 호스트에 닿는 동작이다. 시험이 SSH와 HTTP 대신 가짜를 넣는다.
type topServeGroupRemote struct {
	capture cleanRemoteRunner
	upload  func(ctx context.Context, target, source, destination, mode string, timeout time.Duration) remoteCommandResult
	// fetch는 호스트의 serve에서 sample 하나를 읽는다. token과 port는 runTopServeInstallGroup이 정한다.
	fetch func(ctx context.Context, host remoteHost, token string, port int) topGroupResult
}

func newTopServeGroupRemote() topServeGroupRemote {
	return topServeGroupRemote{
		capture: cleanSSHRunner,
		upload: func(ctx context.Context, target, source, destination, mode string, timeout time.Duration) remoteCommandResult {
			runner := sshRemoteRunner{connectTimeout: configuredDuration(activeConfig.Defaults.Remote.ConnectTimeout, 10*time.Second), outputLimit: remoteOutputLimit}
			return runner.Upload(ctx, target, source, destination, mode, timeout, nil)
		},
		fetch: func(ctx context.Context, host remoteHost, token string, port int) topGroupResult {
			client, err := newTopGroupClient("", token)
			if err != nil {
				return topGroupResult{Host: host.Name, State: topGroupStateInvalid, Detail: err.Error()}
			}
			target := topGroupTarget{name: host.Name, endpoint: topGroupEndpoint(host, false, port)}
			return client.fetch(ctx, target, topServeGroupFetchTimeout, 0, topViewCPU)
		},
	}
}

// topServeGroupFlags는 install에만 있는 option이다. serve와 uninstall은 받지 않는다.
type topServeGroupFlags struct {
	group, hosts, inventory string
}

func addTopServeGroupFlags(set *flag.FlagSet) *topServeGroupFlags {
	flags := &topServeGroupFlags{}
	set.StringVar(&flags.group, "group", "", T("topserve.install.option.group"))
	set.StringVar(&flags.hosts, "host", "", T("topserve.install.option.host"))
	set.StringVar(&flags.inventory, "inventory", "", T("topserve.install.option.inventory"))
	return flags
}

// topServeGroupForwarded는 원격 install에 그대로 넘기는 serve option이다. 경로를 받는 option은 원격의 경로가 되므로 넘기지 않는다.
var topServeGroupForwarded = []string{"listen", "interval", "record-interval", "record-top", "retain", "name"}

// topServeGroupRejected는 그룹 설치에서 받지 않는 option이다. 값이 이 머신이 아니라 원격의 경로라서, 잘못된 경로로 service가 등록된다.
var topServeGroupRejected = []string{"tls-cert", "tls-key", "write", "w"}

type topServeGroupRow struct {
	host    remoteHost
	target  string
	edcPath string
	version string
	// configDir는 원격 edc가 token을 기본으로 찾는 디렉터리다. 원격 셸에서 읽은 절대 경로다.
	configDir string
	// machine은 원격 머신의 식별자다(Linux machine-id, macOS IOPlatformUUID). 읽지 못하면 비어 있다.
	machine string
	serve   string
	action  string
	detail  string
	result  string
}

func (row topServeGroupRow) tokenPath() string {
	return row.configDir + "/top-serve.token"
}

func runTopServeInstallGroup(set *flag.FlagSet, options *topServeFlags, flags *topServeGroupFlags, dryRun, yes bool, host topServeInstallHost) int {
	given := map[string]bool{}
	set.Visit(func(option *flag.Flag) { given[option.Name] = true })
	for _, name := range topServeGroupRejected {
		if given[name] {
			fmt.Fprintln(host.stderr, T("topserve.install.group.error.option", "--"+name))
			return 2
		}
	}
	if _, ok := checkTopServeOptions(set, options, "remote"); !ok {
		return 2
	}
	port, err := topServeGroupPort(options.listen)
	if err != nil {
		fmt.Fprintln(host.stderr, err)
		return 2
	}
	token, err := readTopServeToken(options.tokenFile)
	if err != nil {
		fmt.Fprintln(host.stderr, err)
		fmt.Fprintln(host.stderr, T("topserve.error.token_hint", options.tokenFile))
		return 2
	}
	if err := absolutePaths(&options.tokenFile); err != nil {
		fmt.Fprintln(host.stderr, err)
		return 2
	}
	inventoryPath, hosts, parallel, ok := topServeGroupHosts(flags, host.stderr)
	if !ok {
		return 2
	}
	// 이름은 표본마다 적히므로 여러 호스트에 같은 이름을 주면 서로 구분되지 않는다.
	if given["name"] && len(hosts) != 1 {
		fmt.Fprintln(host.stderr, T("topserve.install.group.error.name"))
		return 2
	}
	// 기존 serve가 이 token으로 답하면 건너뛴다. 호스트를 고르거나 serve option을 주면 다시 설치하려는 뜻으로 본다.
	reinstall := flags.hosts != ""
	for _, name := range topServeGroupForwarded {
		reinstall = reinstall || given[name]
	}
	remote := host.remote
	ctx := context.Background()
	rows := topServeGroupProbe(ctx, remote, hosts, parallel, token, port, reinstall)
	fmt.Fprint(host.stdout, T("topserve.install.group.plan", flags.group, inventoryPath)+"\n"+formatTopServeGroupPlan(rows))
	installs, blocked := 0, 0
	for _, row := range rows {
		switch row.action {
		case topServeGroupActionInstall:
			installs++
		case topServeGroupActionBlocked:
			blocked++
		}
	}
	notes := []string{T("topserve.install.group.token", options.tokenFile)}
	if options.tlsCert == "" {
		notes = append(notes, T("topserve.plaintext"))
	}
	fmt.Fprintln(host.stdout, "\n"+strings.Join(notes, "\n"))
	exit := 0
	if blocked > 0 {
		exit = 1
	}
	if installs == 0 {
		fmt.Fprintln(host.stdout, T("topserve.install.group.nothing"))
		return exit
	}
	if dryRun {
		return exit
	}
	if !yes {
		confirmed, err := host.confirm("", T("topserve.install.group.question", installs))
		if err != nil {
			fmt.Fprintln(host.stderr, err)
			return 1
		}
		if !confirmed {
			fmt.Fprintln(host.stderr, T("topserve.install.cancelled"))
			return 4
		}
	}
	topServeGroupInstall(ctx, remote, rows, parallel, options, given, token, port, host.sleep)
	fmt.Fprint(host.stdout, "\n"+formatTopServeGroupResult(rows))
	for _, row := range rows {
		if row.result != topGroupStateOK && row.action != topServeGroupActionSkip {
			return 1
		}
	}
	return exit
}

// topServeGroupPort는 --listen의 port다. 확인할 때 이 port로 묻는다.
func topServeGroupPort(listen string) (int, error) {
	_, portText, err := net.SplitHostPort(listen)
	if err != nil {
		return 0, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("%s", T("topserve.install.error.port"))
	}
	return port, nil
}

// topServeGroupHosts는 inventory에서 group의 호스트를 읽고, --host가 있으면 그 호스트만 남긴다.
func topServeGroupHosts(flags *topServeGroupFlags, stderr io.Writer) (string, []remoteHost, int, bool) {
	inventoryPath := flags.inventory
	if inventoryPath == "" {
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return "", nil, 0, false
		}
		configDir := remoteConfigDir()
		path, found := discoverRemoteInventory(cwd, configDir)
		if !found {
			fmt.Fprintln(stderr, remoteInventoryNotFound(cwd, configDir))
			return "", nil, 0, false
		}
		inventoryPath = path
	}
	inventory, err := loadRemoteInventory(inventoryPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return "", nil, 0, false
	}
	hosts, err := hostsForRemoteGroup(inventory, flags.group)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return "", nil, 0, false
	}
	if flags.hosts != "" {
		members := map[string]remoteHost{}
		for _, host := range hosts {
			members[host.Name] = host
		}
		var selected []remoteHost
		// 같은 이름을 두 번 고르면 한 호스트에 두 설치가 동시에 돌며 같은 임시 파일과 service를 건드린다.
		chosen := map[string]bool{}
		for _, name := range strings.Split(flags.hosts, ",") {
			name = strings.TrimSpace(name)
			host, ok := members[name]
			if !ok {
				fmt.Fprintln(stderr, T("topserve.install.group.error.host", name, flags.group))
				return "", nil, 0, false
			}
			if chosen[name] {
				continue
			}
			chosen[name] = true
			selected = append(selected, host)
		}
		hosts = selected
	}
	if len(hosts) == 0 {
		fmt.Fprintln(stderr, T("topgroup.error.no_hosts", flags.group))
		return "", nil, 0, false
	}
	return inventoryPath, hosts, remoteParallelForGroup(inventory, flags.group, 0), true
}

// topServeGroupProbeScript는 원격 셸의 PATH에서 edc를 찾고 그 버전과 설정 디렉터리를 줄마다 하나씩 낸다.
// 대화형 셸의 alias나 함수가 아니라 실행 파일을 찾으려고 sh로 PATH를 직접 훑는다. service는 이 절대 경로를 실행한다.
// 설정 디렉터리는 edc의 configPath와 같은 규칙이다: XDG_CONFIG_HOME, 없으면 ~/.config 아래의 edc.
// PATH에 없으면 install.sh의 기본 위치인 ~/.local/bin과 /usr/local/bin을 차례로 본다.
// 마지막 줄의 머신 식별자로 inventory의 두 이름이 같은 머신인지 가린다.
const topServeGroupProbeScript = `p=; IFS=:; for d in $PATH; do if [ -f "$d/edc" ] && [ -x "$d/edc" ]; then p="$d/edc"; break; fi; done; ` +
	`if [ -z "$p" ]; then for c in "$HOME/.local/bin/edc" /usr/local/bin/edc; do if [ -f "$c" ] && [ -x "$c" ]; then p="$c"; break; fi; done; fi; ` +
	`printf 'path=%s\n' "$p"; if [ -n "$p" ]; then printf 'version=%s\n' "$("$p" version 2>/dev/null)"; fi; ` +
	`printf 'config=%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/edc"; ` +
	`m=$(cat /etc/machine-id 2>/dev/null); [ -n "$m" ] || m=$(ioreg -rd1 -c IOPlatformExpertDevice 2>/dev/null | sed -n 's/.*"IOPlatformUUID" = "\(.*\)"/\1/p'); ` +
	`printf 'machine=%s\n' "$m"`

func topServeGroupTarget(host remoteHost) string {
	if host.Target != "" {
		return host.Target
	}
	return host.Name
}

// topServeGroupProbe는 호스트마다 원격 edc를 찾고 serve가 이미 답하는지 묻는다. 아무것도 바꾸지 않는다.
func topServeGroupProbe(ctx context.Context, remote topServeGroupRemote, hosts []remoteHost, parallel int, token string, port int, reinstall bool) []topServeGroupRow {
	rows := make([]topServeGroupRow, len(hosts))
	topServeGroupEach(len(hosts), parallel, func(index int) {
		host := hosts[index]
		row := topServeGroupRow{host: host, target: topServeGroupTarget(host)}
		capture := remote.capture(ctx, row.target, "sh -c "+quoteRemoteShell(topServeGroupProbeScript), topServeGroupProbeTimeout)
		row.readProbe(capture)
		if row.action != topServeGroupActionBlocked {
			result := remote.fetch(ctx, host, token, port)
			row.serve = result.State
			row.action = topServeGroupActionInstall
			switch {
			case result.State == topGroupStateOK && !reinstall:
				row.action = topServeGroupActionSkip
			case result.State == topGroupStateAuth:
				row.detail = T("topserve.install.group.detail.token_replace")
			// TLS로 돌거나 다른 판의 serve는 http 요청에 400이나 다른 schema로 답한다. 묻지 않고 기본 옵션으로 덮어쓰지 않는다.
			case result.State == topGroupStateInvalid || result.State == topGroupStateSchema:
				if reinstall {
					row.detail = T("topserve.install.group.detail.rewrite")
				} else {
					row.action, row.detail = topServeGroupActionBlocked, T("topserve.install.group.detail.differs", result.State)
				}
			}
		}
		rows[index] = row
	})
	topServeGroupSkipSameMachine(rows)
	return rows
}

// topServeGroupSkipSameMachine은 앞 행과 같은 머신의 같은 설정 디렉터리에 설치할 행을 건너뛴다. 두 설치가 동시에 돌면
// 같은 token 파일과 service를 서로 덮어쓴다. 머신 식별자를 읽지 못한 행은 같은 머신으로 보지 않는다.
func topServeGroupSkipSameMachine(rows []topServeGroupRow) {
	first := map[string]string{}
	for index := range rows {
		row := &rows[index]
		if row.action != topServeGroupActionInstall || row.machine == "" {
			continue
		}
		key := row.machine + "\x00" + row.configDir
		if name, seen := first[key]; seen {
			row.action, row.detail = topServeGroupActionSkip, T("topserve.install.group.detail.same_machine", name)
			continue
		}
		first[key] = row.host.Name
	}
}

// readProbe는 탐지 결과를 행에 옮긴다. 설치할 수 없으면 action이 blocked이고 detail에 이유가 있다.
func (row *topServeGroupRow) readProbe(capture remoteCapture) {
	row.action = topServeGroupActionBlocked
	switch {
	case capture.TimedOut:
		row.detail = T("check.group.status.timeout")
		return
	case capture.ExitCode == 255:
		row.detail = strings.TrimSpace(T("check.group.status.unreachable") + "  " + cleanFirstLine(capture.Stderr))
		return
	case capture.Err != nil:
		row.detail = cleanFirstLine(capture.Stderr)
		if row.detail == "" {
			row.detail = fmt.Sprintf("exit %d", capture.ExitCode)
		}
		return
	}
	for _, line := range strings.Split(capture.Stdout, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "path":
			row.edcPath = value
		case "version":
			if fields := strings.Fields(value); len(fields) >= 2 && fields[0] == "edc" {
				row.version = fields[1]
			}
		case "config":
			row.configDir = value
		case "machine":
			row.machine = value
		}
	}
	switch {
	case row.edcPath == "":
		row.detail = T("check.group.status.edc_missing")
	case row.version == "":
		row.detail = T("topserve.install.group.detail.no_version", row.edcPath)
	// 개발 build처럼 버전을 읽지 못하면 versionCompare가 0을 주므로 막지 않는다.
	case versionCompare(row.version, topServeGroupMinVersion) < 0:
		row.detail = T("topserve.install.group.detail.old", row.version, topServeGroupMinVersion)
	case !strings.HasPrefix(row.configDir, "/"):
		row.detail = T("topserve.install.group.detail.config", row.configDir)
	default:
		row.action = ""
	}
}

// topServeGroupInstall은 install 행마다 token을 올리고 원격 install을 실행한 뒤 serve가 이 token으로 답하는지 본다.
func topServeGroupInstall(ctx context.Context, remote topServeGroupRemote, rows []topServeGroupRow, parallel int, options *topServeFlags, given map[string]bool, token string, port int, sleep func(time.Duration)) {
	var forwarded strings.Builder
	for _, name := range topServeGroupForwarded {
		if given[name] {
			value := ""
			switch name {
			case "listen":
				value = options.listen
			case "interval":
				value = options.interval.String()
			case "record-interval":
				value = options.recordInterval.String()
			case "record-top":
				value = strconv.Itoa(options.recordTop)
			case "retain":
				value = options.retain
			case "name":
				value = options.name
			}
			forwarded.WriteString(" --" + name + " " + quoteRemoteShell(value))
		}
	}
	topServeGroupEach(len(rows), parallel, func(index int) {
		row := &rows[index]
		if row.action != topServeGroupActionInstall {
			return
		}
		row.result, row.detail = "", ""
		// 새로 만드는 디렉터리만 0700이 된다. 이미 있는 디렉터리의 권한은 바꾸지 않는다.
		mkdir := remote.capture(ctx, row.target, "(umask 077 && mkdir -p "+quoteRemoteShell(row.configDir)+")", topServeGroupProbeTimeout)
		if mkdir.Err != nil {
			row.result, row.detail = topServeGroupFailed, T("topserve.install.group.detail.mkdir", row.configDir, topServeGroupCaptureDetail(mkdir))
			return
		}
		// 임시 이름으로 올린 뒤 바꾼다. 이 머신이 그룹에 들어 있으면 원본과 대상이 같은 파일이라, 바로 덮어쓰면 token이 잘릴 수 있다.
		temporary := row.tokenPath() + ".upload"
		upload := remote.upload(ctx, row.target, options.tokenFile, temporary, "0600", topServeGroupUploadTimeout)
		if upload.Err != nil {
			detail := cleanFirstLine(upload.Output)
			if detail == "" {
				detail = upload.Err.Error()
			}
			row.result, row.detail = topServeGroupFailed, T("topserve.install.group.detail.upload", detail)
			return
		}
		install := remote.capture(ctx, row.target, topServeGroupInstallCommand(row, temporary, forwarded.String()), topServeGroupInstallTimeout)
		if install.Err != nil {
			row.result, row.detail = topServeGroupFailed, T("topserve.install.group.detail.install", topServeGroupCaptureDetail(install))
			return
		}
		result := remote.fetch(ctx, row.host, token, port)
		for waited := time.Duration(0); result.State != topGroupStateOK && waited < topServeGroupVerifyWait; waited += topServeGroupVerifyPoll {
			sleep(topServeGroupVerifyPoll)
			result = remote.fetch(ctx, row.host, token, port)
		}
		row.result, row.detail = result.State, result.Detail
		// install은 service가 돌고 port가 열린 것을 확인하고 끝났다. 여기서 못 읽으면 이 머신에서 그 주소에 닿지 않는 것이다.
		if result.State != topGroupStateOK {
			row.detail = T("topserve.install.group.detail.unverified", strings.TrimSpace(result.State+" "+result.Detail))
		}
	})
}

// topServeGroupInstallCommand는 올린 token을 제자리에 옮기고 install을 실행한다. install이 실패하면 token을 이전 상태로 되돌려,
// 기존 serve가 다음 재시작에 다른 token을 읽는 반쪽 상태를 남기지 않는다. 종료 코드는 install의 것이다.
func topServeGroupInstallCommand(row *topServeGroupRow, temporary, forwarded string) string {
	token, upload, previous := quoteRemoteShell(row.tokenPath()), quoteRemoteShell(temporary), quoteRemoteShell(row.tokenPath()+".previous")
	install := quoteRemoteShell(row.edcPath) + " top serve install --yes --token-file " + token + forwarded
	return "had=0; if [ -f " + token + " ]; then cp -p " + token + " " + previous + " || exit 1; had=1; fi; " +
		"mv -f " + upload + " " + token + " || exit 1; " + install + "; status=$?; " +
		"if [ $status -ne 0 ]; then if [ $had = 1 ]; then mv -f " + previous + " " + token + "; else rm -f " + token + "; fi; " +
		"else rm -f " + previous + "; fi; exit $status"
}

// topServeGroupCaptureDetail은 실패한 원격 명령의 마지막 오류 줄이다. install은 원인을 마지막 줄에 쓴다.
func topServeGroupCaptureDetail(capture remoteCapture) string {
	if capture.TimedOut {
		return T("check.group.status.timeout")
	}
	lines := strings.Split(strings.TrimSpace(capture.Stderr), "\n")
	if detail := strings.TrimSpace(lines[len(lines)-1]); detail != "" {
		return detail
	}
	if detail := cleanFirstLine(capture.Stdout); detail != "" {
		return detail
	}
	return fmt.Sprintf("exit %d", capture.ExitCode)
}

// topServeGroupEach는 count개의 일을 parallel개씩 동시에 돌리고 모두 끝날 때까지 기다린다.
func topServeGroupEach(count, parallel int, work func(index int)) {
	parallel = max(parallel, 1)
	slots := make(chan struct{}, parallel)
	var running sync.WaitGroup
	for index := range count {
		running.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() {
				<-slots
				running.Done()
			}()
			work(index)
		}()
	}
	running.Wait()
}

func topServeGroupTable(table [][]string) string {
	widths := make([]int, len(table[0]))
	for _, cells := range table {
		for index, cell := range cells {
			widths[index] = max(widths[index], liveWidth(cell))
		}
	}
	var builder strings.Builder
	for _, cells := range table {
		parts := make([]string, len(cells))
		for index, cell := range cells {
			parts[index] = cleanPad(cell, widths[index])
		}
		builder.WriteString(strings.TrimRight(strings.Join(parts, "  "), " ") + "\n")
	}
	return builder.String()
}

func formatTopServeGroupPlan(rows []topServeGroupRow) string {
	table := [][]string{{T("topserve.install.group.col.host"), T("topserve.install.group.col.edc"), T("topserve.install.group.col.serve"),
		T("topserve.install.group.col.action"), T("topserve.install.group.col.detail")}}
	for _, row := range rows {
		edc := "-"
		if row.edcPath != "" {
			edc = strings.TrimSpace(row.edcPath + " " + row.version)
		}
		serve := row.serve
		if serve == "" {
			serve = "-"
		}
		table = append(table, []string{row.host.Name, edc, serve, T("topserve.install.group.action." + row.action), row.detail})
	}
	return topServeGroupTable(table)
}

func formatTopServeGroupResult(rows []topServeGroupRow) string {
	table := [][]string{{T("topserve.install.group.col.host"), T("topserve.install.group.col.result"), T("topserve.install.group.col.detail")}}
	for _, row := range rows {
		result := row.result
		switch row.action {
		case topServeGroupActionSkip:
			result = T("topserve.install.group.action.skip")
		case topServeGroupActionBlocked:
			result = T("topserve.install.group.action.blocked")
		}
		table = append(table, []string{row.host.Name, result, row.detail})
	}
	return topServeGroupTable(table)
}
