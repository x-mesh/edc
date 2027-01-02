package edc

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

func runCompletion(args []string) int {
	usage := T("cli.usage", subcommandUsage("completion"))
	if len(args) == 0 {
		choice, ok := promptMissingSubcommand("completion")
		if !ok {
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
		args = []string{choice}
	}
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "zsh":
		fmt.Fprint(os.Stdout, renderCompletion(zshCompletion, zshCommandList()))
	case "bash":
		fmt.Fprint(os.Stdout, renderCompletion(bashCompletion, bashCommandList()))
	case "groups":
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		configDir := remoteConfigDir()
		return writeCompletionGroupsWithPath(os.Stdout, cwd, configDir, configuredString(activeConfig.Defaults.Remote.Inventory, ""))
	case "ai-tasks":
		// 완성 script만 부르는 내부 하위 명령이다. usage 문구는 script가 읽으므로 고정해 두고 여기에 넣지 않는다.
		home, _ := os.UserHomeDir()
		return writeCompletionAITasks(os.Stdout, aiClaudeDir(home), time.Now())
	default:
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	return 0
}

// writeCompletionAITasks는 지금 도는 agent, shell, monitor를 "ID:설명" 한 줄씩 쓴다. zsh는 _describe로 설명을 보이고
// bash는 ID만 잘라 쓴다. 세션은 ID가 길고 edc ai sessions에서 고르므로 넣지 않는다.
func writeCompletionAITasks(writer io.Writer, claudeDir string, now time.Time) int {
	tasks, err := newAITaskReader(newAIEventTail()).list(claudeDir, now)
	if err != nil {
		return 0
	}
	for _, task := range tasks {
		if task.Kind == "session" {
			continue
		}
		description := strings.Join(strings.Fields(task.Kind+" "+task.Description), " ")
		fmt.Fprintf(writer, "%s:%s\n", task.ID, description)
	}
	return 0
}

// renderCompletion은 script의 명령 목록 자리를 commandDocs에서 만든 목록으로 채운다.
// help 출력과 completion이 같은 표를 읽으므로 설명이 서로 어긋나지 않는다.
func renderCompletion(script, commands string) string {
	script = strings.Replace(script, "@@COMMANDS@@", commands, 1)
	script = strings.ReplaceAll(script, "@@SETUP_KEYS@@", strings.Join(setupSetKeyNames(), " "))
	traceCommands := make([]string, 0, len(traceProtocolRegistry)+1)
	for _, protocol := range traceProtocolRegistry {
		traceCommands = append(traceCommands, protocol.name)
	}
	traceCommands = append(traceCommands, "show")
	return strings.ReplaceAll(script, "@@TRACE_COMMANDS@@", strings.Join(traceCommands, " "))
}

func zshCommandList() string {
	var builder strings.Builder
	for _, doc := range commandSummaries() {
		fmt.Fprintf(&builder, "        '%s:%s'\n", doc.name, doc.summary())
	}
	builder.WriteString("        'help:" + T("help.help_command_summary") + "'")
	return builder.String()
}

func bashCommandList() string {
	return strings.Join(append(commandNames(), "help"), " ")
}

// writeCompletionGroups는 shell completion이 읽도록 inventory group 이름을 한 줄에 하나씩 쓴다.
func writeCompletionGroups(writer io.Writer, cwd, configDir string) int {
	return writeCompletionGroupsWithPath(writer, cwd, configDir, "")
}

func writeCompletionGroupsWithPath(writer io.Writer, cwd, configDir, configuredPath string) int {
	path := configuredPath
	found := path != ""
	if !found {
		path, found = discoverRemoteInventory(cwd, configDir)
	}
	if !found {
		fmt.Fprintln(os.Stderr, remoteInventoryNotFound(cwd, configDir))
		return 2
	}
	inventory, err := loadRemoteInventory(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	for _, group := range remoteGroupNames(inventory) {
		fmt.Fprintln(writer, group)
	}
	return 0
}

const zshCompletion = `#compdef edc
compdef _edc edc

# edc completion zsh 출력. source <(edc completion zsh)로 읽거나 fpath에 _edc 파일로 둔다.

_edc_remote_groups() {
  local -a groups
  groups=(${(f)"$(edc completion groups 2>/dev/null)"})
  (( ${#groups} )) && _describe -t groups 'inventory group' groups
}

_edc_ai_tasks() {
  local -a tasks
  tasks=(${(f)"$(edc completion ai-tasks 2>/dev/null)"})
  (( ${#tasks} )) && _describe -t tasks 'running agent, shell, or monitor' tasks
}

_edc_log_history() {
  local -a words=("${words[@]:1}")
  local CURRENT=$((CURRENT-1))
  _arguments -S -A "-*" '--dir[로그 디렉터리]:directory:_directories' '--file[로그 파일]:path:_files' '--key[명령 키]:key' '--command[명령별 키 목록]:command:_command_names -e' '--limit[최근 실행 수]:count' '--failed[실패만 조회]' '--follow[시작·종료 이벤트 출력]' '--json[--follow JSONL 출력 경로]:path:_files' '*:command:_command_names -e'
}

_edc_history_target() {
  _alternative 'commands:history command:(list top process overview export trend growth prune log)' 'files:database:_files'
}

# exits.yaml은 로그인마다 바뀌지 않는 로컬 파일이라, remote group처럼 edc를 부르지 않고 grep으로
# 이름만 뽑는다. .edc/exits.yaml을 cwd/exits.yaml보다 먼저 본다(discoverRemoteFile과 같은 순서).
_edc_route_exits() {
  local -a exits
  local file
  for file in .edc/exits.yaml exits.yaml; do
    [[ -f $file ]] || continue
    exits=(${(f)"$(grep -E '^[[:space:]]*-?[[:space:]]*name:' "$file" 2>/dev/null | sed -E 's/.*name:[[:space:]]*//')"})
    break
  done
  (( ${#exits} )) && _describe -t exits 'exit name' exits
}

_edc() {
  local curcontext="$curcontext" state line
  typeset -A opt_args
  local -a common
  common=(
    '--timeout[실행 제한 시간]:duration'
    '--json[JSON 출력 경로, stdout은 -]:path:_files'
    '(-v --verbose)'{-v,--verbose}'[상세 evidence 출력]'
    '--redact[민감정보 redaction]'
  )
  # 완성할 값이 없는 인자에도 {:}를 적는다. 동작을 비우면 zsh가 안내문만 띄우고 option을 입력하지 않는다.
  _arguments -C '1:command:->command' '*::arg:->args' && return
  case $state in
    command)
      local -a commands
      commands=(
@@COMMANDS@@
      )
      _describe -t commands 'edc command' commands
      ;;
    args)
      case $words[1] in
        shell)
          _arguments "1:shell:(zsh bash)" "--no-alias[completion only]"
          ;;
        top)
          if [[ $words[2] == setup ]] && (( CURRENT > 2 )); then return 1; fi
          if [[ $words[2] == serve ]] && (( CURRENT > 3 )) && [[ $words[3] == uninstall ]]; then
            _arguments '1:subcommand:(setup serve)' '2:action:' '(-n --dry-run)'{-n,--dry-run}'[바꾸지 않고 계획만 출력]' '--yes[확인 생략]'
            return
          fi
          if [[ $words[2] == serve ]] && (( CURRENT > 3 )) && [[ $words[3] == install ]]; then
            _arguments '1:subcommand:(setup serve)' '2:action:' '--group[설치할 inventory group]:group:_edc_remote_groups' '--host[--group에서 고를 host]:hosts' '--inventory[inventory 파일]:path:_files' '(-n --dry-run)'{-n,--dry-run}'[바꾸지 않고 계획만 출력]' '--yes[확인 생략]' '--listen[수신 주소]:address' '--token-file[토큰 파일, 권한 0600]:path:_files' '--name[sample에 쓸 host 이름]:name' '--interval[sampling interval]:duration' '--tls-cert[TLS 인증서]:path:_files' '--tls-key[TLS 개인 키]:path:_files' '(-w --write)'{-w,--write}'[SQLite 기록 경로]::path:_files' '--record-interval[기록할 sample 간격]:duration' '--record-top[순위별로 기록할 process 수]:count' '--retain[serve가 기록한 run 보존 기간]:age'
            return
          fi
          if [[ $words[2] == serve ]] && (( CURRENT == 3 )) && [[ $PREFIX != -* ]]; then
            _arguments '1:subcommand:(setup serve)' '2::action:(install uninstall)'
            return
          fi
          if [[ $words[2] == serve ]] && (( CURRENT > 2 )); then
            _arguments '1:subcommand:(setup serve)' '--listen[수신 주소]:address' '--token-file[토큰 파일, 권한 0600]:path:_files' '--name[sample에 쓸 host 이름]:name' '--interval[sampling interval]:duration' '--tls-cert[TLS 인증서]:path:_files' '--tls-key[TLS 개인 키]:path:_files' '(-w --write)'{-w,--write}'[SQLite 기록, 경로 생략 시 기본 DB]::path:_files' '--record-interval[기록할 sample 간격]:duration' '--record-top[순위별로 기록할 process 수]:count' '--retain[serve가 기록한 run 보존 기간]:age'
            return
          fi
          _arguments '1::subcommand:(setup serve)' '--group[inventory group의 top serve를 읽음]:group:_edc_remote_groups' '--inventory[inventory 파일]:path:_files' '--token-file[토큰 파일]:path:_files' '--port[top serve port]:port' '--ca[serve 인증서 CA PEM]:path:_files' '--since[--group 기록을 읽을 최근 기간]:duration' '--from[--group 기록 시작 RFC3339]:time' '--to[--group 기록 끝 RFC3339]:time' '--limit[호스트마다 읽을 최대 표본 수]:count' '--step[--group 기록을 묶을 구간 길이]:duration' '--local[serve 없이 이 머신 행 추가]' '--interval[sampling interval]:duration' '--count[출력 row 수]:count' '--auto-record[이상 감지 시 기록]' '--retain[이력 보존 기간]:age' '--top[표시할 process 수]:count' '--sort[process 정렬]:order:(cpu mem)' '--full[전체 명령줄]' '--interactive[NO_COLOR에서도 터미널 대시보드]' '--no-header[header 생략]' '--process[process filter]:filter' '--split=-[박스 화면, =all은 전체]::views:(all none cpu mem disk net psi)' '--interface[net 값에 더할 interface]:interfaces:(all physical)' '--view[처음 보기]:view:(all cpu memory disk network pressure split)' '--panels[표 아래 패널]:panels:(none cpu mem disk net psi ai events)' '--columns[all 보기 열 그룹, +는 자세히]:columns:(all net net+ cpu cpu+ mem mem+ disk disk+ psi psi+ ai ai+)' '(-d --detail --ebpf)'{-d,--detail,--ebpf}'[eBPF details]' '(-w --write)'{-w,--write}'[SQLite 기록, 경로 생략 시 기본 DB]::path:_files' '--json[sample당 한 줄 JSON 출력 경로]:path:_files'
          ;;
        history)
          local -a history_time history_run history_json history_limit history_metrics history_process
          history_time=('--from[시작 시각]:RFC3339' '--to[종료 시각]:RFC3339')
          history_run=('--run[실행 ID]:id')
          history_json=('--json[JSON 출력 경로]:path:_files')
          history_limit=('--limit[최대 결과 수]:count')
          history_metrics=('--metric[지표 이름]:metric' '--min[최솟값]:number' '--max[최댓값]:number')
          history_process=('--process[process filter]:filter')
          case $words[2] in
            log) _edc_log_history; return ;;
            overview) _arguments '1:subcommand:' $history_run $history_time $history_json '2:database:_files' ;;
            list) _arguments '1:subcommand:' $history_run $history_time $history_json $history_limit '--auto[자동 기록만]' '2:database:_files' ;;
            top) _arguments '1:subcommand:' $history_run $history_time $history_json $history_limit $history_metrics '2:database:_files' ;;
            process) _arguments '1:subcommand:' $history_run $history_time $history_json $history_limit $history_metrics $history_process '2:database:_files' ;;
            export) _arguments '1:subcommand:' $history_run '--output[보고서 파일]:path:_files' '2:database:_files' ;;
            trend) _arguments '1:subcommand:' $history_run $history_time $history_json $history_process '--metric[지표 이름]:metric' '--probe[스냅샷 결과]:probe' '--by[구간]:period:(hour day week)' '--each[프로세스마다 한 줄]' '2:database:_files' ;;
            growth) _arguments '1:subcommand:' $history_time $history_json $history_process '--root[du 경로]:path:_files -/' '2:database:_files' ;;
            prune) _arguments '1:subcommand:' '--older-than[보관 기간]:age' '--command[기록 종류]:command:(top snapshot)' '--dry-run[삭제 없이 개수만]' '--yes[묻지 않고 삭제]' '--vacuum[파일 크기 줄이기]' '2:database:_files' ;;
            *) _arguments $history_run $history_time $history_json $history_limit '--auto[자동 기록만]' '1:subcommand or database:_edc_history_target' ;;
          esac
          ;;
        watch)
          if [[ $words[2] == fs ]]; then
            _arguments '1:subcommand:(http fs)' '(-r --recursive)'{-r,--recursive}'[하위 디렉터리 감시]' '--event[파일 이벤트]:events:(create modify remove rename)' '--match[감시 루트 기준 glob]:glob' '--exec[실행할 shell command]:command' '--rules[YAML rule 파일]:path:_files' '--exclude[제외 glob]:glob' '--debounce[이벤트 묶음 시간]:duration' '--timeout[action 제한 시간]:duration' '--duration[감시 시간]:duration' '--json[JSONL 출력 경로]:path:_files' '--dry-run[action 미실행]' '--smart[한 변경을 한 줄로 합치고 시끄러운 디렉터리를 알림]' '--no-smart[이벤트를 모두 출력]' '--driver[감시 방식]:driver:(auto fanotify inotify)' '--no-default-exclude[기본 제외 목록을 쓰지 않음]' '2:directory:_files -/'
          else
            _arguments $common '(-i --interval)'{-i,--interval}'[sample 간격(초)]:seconds' '--duration[관측 시간]:duration' '--expect-status[기대 HTTP status]:code' '1:subcommand:(http fs)' '2:host or URL:_hosts'
          fi
          ;;
        info)
          _arguments '--public[public IP, 지역, ASN 조회. --public=false로 끕니다]' '--timeout[public 조회 제한 시간]:duration' '(-v --verbose)'{-v,--verbose}'[조회 실패 원인 출력]' '*:section:(system network disk memory process listen limits)'
          ;;
        doctor)
          _arguments $common '--profile[default 또는 full]:profile:(default full)' '--all-ips[DNS 응답 IP별 직접 연결 검사]' '1:host or URL:_hosts'
          ;;
        dns)
          _arguments $common '--resolver[비교할 DNS 서버]:IP' '1:subcommand:(lookup compare config)' '2:host:_hosts'
          ;;
        tcp)
          _arguments $common '--identify[연결 뒤 프로토콜 판별]' '--debug[과정과 탐침 송수신 해석]' '-vv[--debug와 같음]' '-vvv[--debug=raw와 같음]' '(-w --wait)'{-w,--wait}'[연결될 때까지 대기, 제한은 =5m처럼]' '--diagnose[이벤트 추적과 함께 반복 시도]' {-c,--count}'[시도 횟수]:count' {-i,--interval}'[시도 간격, -c 없으면 Ctrl-C까지 반복]:duration' '-t[--timeout과 같음]:duration' '--peer[함께 tcp expect를 실행할 ssh host]:host:_hosts' '--from[expect: 출발 주소나 대역]:address' '--duration[expect: 기다릴 시간]:duration' '--until[expect: 멈출 때]:until:(syn handshake)' '--stop-after[expect: 연결 시도 N개 뒤 멈춤]:count' '--listen[expect: 임시 listener 열기]' '--ports[scan: 확인할 port와 범위]:ports' '--parallel[scan: 동시 연결 수]:count' '1:subcommand:(check expect scan)' '2:host\:port, port, or host:{:}'
          ;;
        tls)
          _arguments $common '--min-days[인증서 남은 일수 하한, 미만이면 fail]:days' '1:subcommand:(check)' '2:host\:port:{:}'
          ;;
        http)
          _arguments $common '--expect-status[기대 HTTP status code]:code' '*'{-H,--header}'[요청 header 추가]:header' '--body[마지막 응답 본문 저장, stdout은 -]:path:_files' '1:subcommand:(check)' '2:URL:{:}'
          ;;
        net)
          _arguments $common '--max[mtu: 시도할 가장 큰 packet 크기]:bytes' '1:subcommand:(interfaces route ping trace mtu)' '2:host:_hosts'
          ;;
        route)
          case $words[2] in
            switch)
              _arguments $common '1:subcommand:(check switch status rollback)' \
                '--to[전환할 출구 이름]:name:_edc_route_exits' \
                '--seconds[롤백 유예(초), 10-900]:seconds' \
                '--exits[exits.yaml 경로]:path:_files' \
                '--force[자기 차단 위험이 높고 안전장치가 미확인이어도 전환]' \
                '--yes[신원 확인이 일치하면 확인 생략]' \
                '(-n --dry-run)'{-n,--dry-run}'[아무것도 바꾸지 않고 계획만 출력]'
              ;;
            rollback)
              _arguments $common '1:subcommand:(check switch status rollback)' '--state[route 상태 파일 경로]:path:_files'
              ;;
            check|status)
              _arguments $common '1:subcommand:(check switch status rollback)'
              ;;
            *)
              _arguments '1:subcommand:(check switch status rollback)'
              ;;
          esac
          ;;
        change)
          case $words[2] in
            apply)
              _arguments '1:subcommand:(apply status confirm rollback)' '--kind[change adapter]:kind:(authorized-keys iptables)' '--path[authorized_keys path]:path:_files' '--content-file[new authorized_keys file]:path:_files' '--rules-file[iptables-save rules file]:path:_files' '--seconds[rollback grace in seconds]:seconds' '--yes[confirm after apply]' $common
              ;;
            confirm|rollback)
              _arguments '1:subcommand:(apply status confirm rollback)' '--state[change state file]:path:_files' $common
              ;;
            status)
              _arguments $common '1:subcommand:(apply status confirm rollback)'
              ;;
            *)
              _arguments '1:subcommand:(apply status confirm rollback)'
              ;;
          esac
          ;;
        disk)
          case $words[2] in
            grow)
              _arguments $common '(-n --dry-run)'{-n,--dry-run}'[print the plan and exit]' '--yes[skip the confirmation]' '1:mount:_directories'
              ;;
            detach)
              _arguments $common '(-n --dry-run)'{-n,--dry-run}'[print the plan and exit]' '--yes[skip the confirmation]' '*:mount:_directories'
              ;;
            check)
              _arguments $common '1:mount:_directories'
              ;;
            *)
              _arguments '1:subcommand:(check grow detach)'
              ;;
          esac
          ;;
        listen)
          # listen의 -v는 evidence를 펼치지 않고 열을 늘린다. 공용 설명을 빼고 이 명령의 것을 쓴다.
          _arguments ${common:#*verbose*} '(-b --browse -B --no-browse)'{-b,--browse}'[소켓 목록 탐색; r로 새로고침]' '(-B --no-browse -b --browse)'{-B,--no-browse}'[한 번 출력 후 종료]' '--tcp[TCP socket만 봅니다]' '(-u --udp)'{-u,--udp}'[바인드된 UDP socket만 봅니다]' '--unix[unix domain socket만 봅니다]' '--all[TCP와 UDP, unix domain socket을 모두 봅니다]' '--full[행마다 작업 디렉터리와 명령줄 표시]' '--watch[포트 변화 관측]' '(-i --interval)'{-i,--interval}'[관측 간격(초)]:seconds' '--duration[관측 시간]:duration' '(-v --verbose)'{-v,--verbose}'[계정과 descriptor, 큐 열을 함께 엽니다]'
          ;;
        audit)
          _arguments $common
          ;;
        check)
          _arguments $common '--routine[실행할 점검 루틴]:routine' '--group[호스트마다 실행할 inventory group]:group:_edc_remote_groups' '--inventory[inventory 파일]:path:_files' '--notify[결과를 webhook으로 전송]' '1::routine:{:}'
          ;;
        events)
          _arguments $common '--since[읽을 기간]:duration'
          ;;
        clean)
          # clean의 -v는 evidence를 펼치지 않고 모든 후보를 보인다.
          _arguments ${common:#*verbose*} '--progress[진행 상황을 stderr에 출력]' '(-w --workers)'{-w,--workers}'[병렬 작업 수]:count' '*--project[빌드 폴더를 찾을 루트]:path:_files -/' '--group[호스트마다 실행할 inventory group]:group:_edc_remote_groups' '--inventory[inventory 파일]:path:_files' '(-v --verbose)'{-v,--verbose}'[모든 후보와 정리 명령 표시]'
          ;;
        where)
          _arguments $common '--provider[측정할 사업자]:provider:(all aws gcp)' '--count[지역마다 측정할 횟수]:count'
          ;;
        svc)
          _arguments $common '--all[실행 중이 아닌 service도 포함]' '1::unit:{:}'
          ;;
        proc)
          _arguments $common '1:pid or name:{:}'
          ;;
        jobs)
          _arguments $common '--notify[결과를 webhook으로 전송]'
          ;;
        ctr)
          _arguments $common '--all[정상 종료된 container도 포함]' '--collector-image[상세 조회에 쓸 로컬 collector image]:image' '1::container:{:}'
          ;;
        alias)
          _arguments '1::shell:(zsh bash)' '--plain[guard 없이 alias 줄만 출력]'
          ;;
        update)
          _arguments '--check[새 버전이 있는지만 확인]' '--yes[확인 생략]' '--timeout[실행 제한 시간]:duration'
          ;;
        changes)
          # changes의 -v는 evidence를 펼치지 않고 표의 모든 줄을 보인다.
          _arguments ${common:#*verbose*} '--since[볼 시간 범위]:duration' '(-v --verbose)'{-v,--verbose}'[50줄에서 자르지 않고 모두 봅니다]'
          ;;
        quality)
          _arguments $common '--server[응답성 측정 config URL]:url'
          ;;
        capture)
          _arguments '--mode[캡처 방식]:mode:(pcap events)' '--interface[capture할 interface]:interface' '--duration[capture 시간]:duration' '--count[packet 수]:count' '--filter[BPF filter]:filter' '--output[pcap 저장 경로]:path:_files' '--yes[확인 생략]'
          ;;
        trace)
          if (( CURRENT == 2 )); then _arguments '1:subcommand:(@@TRACE_COMMANDS@@)'; return; fi
          local trace_command=$words[2]
          local -a words=("${words[@]:1}")
          local CURRENT=$((CURRENT-1))
          local -a trace_common trace_detail trace_flow trace_mac_tls trace_mac_keylog
          trace_common=('--duration[trace 시간]:duration' '--process[process filter]:process' '--container[컨테이너]:container' '--json[JSON 저장 경로]:path:_files')
          trace_detail=('--raw[raw event JSONL 출력]' '(-d --detail)'{-d,--detail}'[자세히 보기]')
          trace_flow=('--container[컨테이너]:container' '(-d --detail)'{-d,--detail}'[자세히 보기]')
          if [[ $OSTYPE == darwin* ]]; then
            trace_mac_tls=('--tls=-[OpenSSL 평문, =경로는 그 파일만]::path:_files')
            trace_mac_keylog=('--tls-keylog[TLS key log 파일]:path:_files')
          fi
          case $trace_command in
            *,*) _arguments $trace_common '(-d --detail)'{-d,--detail}'[자세히 보기]' '--destination[destination filter]:host\:port' '--yes[확인 생략]' ;;
            io) _arguments $trace_common $trace_detail '--slow[최소 지연]:duration' '--device[블록 장치]:device' '--group-by[그룹 기준]:group:(device process cgroup event)' ;;
            sched) _arguments $trace_common $trace_detail '--slow[최소 지연]:duration' '--group-by[그룹 기준]:group:(process cgroup event)' ;;
            exec) _arguments $trace_common $trace_detail '--signal[시그널 필터]:signal' '--group-by[그룹 기준]:group:(process parent cgroup event)' ;;
            syscall) _arguments -S $trace_common '--group-by[그룹 기준]:group:(process syscall cgroup pid,syscall)' '--syscall[시스템 호출 필터]:syscall' '--slow[최소 지연]:duration' '--errors[오류 필터]:error' '--raw[raw event JSONL 출력]' '--all[모든 호출]' '--files[파일 호출]' '--no-files[파일 호출 제외]' '--fd-path[파일 경로 표시]' '1:separator:(--)' '2:command:_command_names -e' '*::command argument' ;;
            priv) _arguments $trace_common '--raw[raw event JSONL 출력]' '--denied[거부된 이벤트만]' ;;
            reclaim) _arguments $trace_common '--raw[raw event JSONL 출력]' '--slow[최소 지연]:duration' '--group-by[그룹 기준]:group:(process cgroup kind)' ;;
            cpu) _arguments $trace_common '--frequency[수집 주파수]:count' '--folded[스택 저장 경로]:path:_files' '--off-cpu[off-CPU 수집]' '--yes[확인 생략]' ;;
            lock) _arguments $trace_common '--kind[잠금 종류]:kind:(kernel futex)' ;;
            drop) _arguments $trace_common $trace_detail '--reason[드롭 사유]:reason' '--group-by[그룹 기준]:group' '--destination[destination filter]:host\:port' '--live[실시간 event 출력]' '--yes[확인 생략]' ;;
            socket) _arguments $trace_common $trace_detail '--payload=-[message 출력]::mode:(all)' '--group-by[그룹 기준]:group' '--destination[destination filter]:host\:port' '--live[실시간 event 출력]' '--yes[확인 생략]' '1:socket path:_files' ;;
            tcp|udp) _arguments '--duration[trace 시간]:duration' '--container[컨테이너]:container' '--json[JSON 저장 경로]:path:_files' '--raw[raw event JSONL 출력]' '--live[실시간 event 출력]' '--group-by[그룹 기준]:group:(source target port process event)' '--process[process filter]:process' '--destination[destination filter]:host\:port' '(-d --detail)'{-d,--detail}'[연결별 상세 요약]' '--yes[확인 생략]' ;;
            dns) _arguments '--duration[trace 시간]:duration' $trace_flow '--json[JSON 저장 경로]:path:_files' '--raw[raw event JSONL 출력]' '--live[실시간 event 출력]' '--group-by[그룹 기준]:group:(source target process event)' '--process[process filter]:process' '--destination[DNS server filter]:host\:port' '--side[DNS 관측 쪽]:side:(client server)' '--yes[확인 생략]' ;;
            http) _arguments '--duration[trace 시간]:duration' $trace_flow $trace_mac_keylog '--json[JSON 저장 경로]:path:_files' '--raw[raw event JSONL 출력]' '--live[실시간 event 출력]' '--group-by[그룹 기준]:group:(source target port process event path)' '--process[process filter]:process' '--destination[destination filter]:host\:port' '--side[관측 쪽]:side:(client server)' '--payload=-[message 출력, =all은 전체]::mode:(all)' '--show-secrets[가린 header 값 출력]' '--stats-only[그룹 통계만, event 보관 안 함]' '--tls=-[OpenSSL HTTPS 평문, =경로는 그 파일만]::path:_files' '--port[HTTP 서버 port]:port' '--yes[확인 생략]' ;;
            mysql) _arguments '--duration[trace 시간]:duration' $trace_flow $trace_mac_tls '--slow[느린 질의만, 예: 250ms]:duration' '--json[JSON 저장 경로]:path:_files' '--raw[raw event JSONL 출력]' '--live[실시간 event 출력]' '--group-by[그룹 기준]:group:(source target port process event)' '--process[process filter]:process' '--destination[destination filter]:host\:port' '--side[관측 쪽]:side:(client server)' '--show-secrets[SQL 문자열 출력]' '--port[MySQL 서버 port]:port' '--yes[확인 생략]' ;;
            clickhouse) _arguments '--duration[trace 시간]:duration' $trace_flow '--json[JSON 저장 경로]:path:_files' '--raw[raw event JSONL 출력]' '--live[실시간 event 출력]' '--group-by[그룹 기준]:group:(source target port process event)' '--process[process filter]:process' '--destination[destination filter]:host\:port' '--side[관측 쪽]:side:(client server)' '--slow[느린 질의만, 예: 250ms]:duration' '--show-secrets[SQL 문자열 출력]' '--port[ClickHouse native port]:port' '--http-port[ClickHouse HTTP port]:port' '--yes[확인 생략]' ;;
            postgres) _arguments '--duration[trace 시간]:duration' $trace_flow '--json[JSON 저장 경로]:path:_files' '--raw[raw event JSONL 출력]' '--live[실시간 event 출력]' '--group-by[그룹 기준]:group:(source target port process event)' '--process[process filter]:process' '--destination[destination filter]:host\:port' '--side[관측 쪽]:side:(client server)' '--slow[느린 요청만, 예: 250ms]:duration' '--show-secrets[SQL 문자열 출력]' '--port[PostgreSQL 서버 port]:port' '--yes[확인 생략]' ;;
            redis) _arguments '--duration[trace 시간]:duration' $trace_flow $trace_mac_tls '--json[JSON 저장 경로]:path:_files' '--raw[raw event JSONL 출력]' '--live[실시간 event 출력]' '--group-by[그룹 기준]:group:(source target port process event)' '--process[process filter]:process' '--destination[destination filter]:host\:port' '--side[관측 쪽]:side:(client server)' '--slow[느린 명령만, 예: 250ms]:duration' '--show-secrets[인자와 값 preview 출력]' '--port[Redis 서버 port]:port' '--yes[확인 생략]' ;;
            why) _arguments '--duration[trace 시간]:duration' '--process[process filter]:process' '--port[요청을 받은 서버 port]:port' '--with[함께 기록할 DB trace]:database:(mysql postgres redis)' '--out[기록 디렉터리]:directory:_directories' ;;
            show) _arguments '--group-by[그룹 기준]:group' '--process[process filter]:process' '--destination[destination filter]:host\:port' '--json[JSON 저장 경로]:path:_files' '(-d --detail)'{-d,--detail}'[자세히 보기]' '*:trace recording:_files' ;;
            arp|ndp) _arguments '--duration[trace 시간]:duration' '--process[process filter]:process' '(-d --detail)'{-d,--detail}'[자세히 보기]' '--json[JSON 저장 경로]:path:_files' '--raw[raw event JSONL 출력]' '--live[실시간 event 출력]' '--group-by[그룹 기준]:group:(source target event)' '--destination[IP filter]:ip' ;;
          esac
          ;;
        log)
          if [[ $words[2] == history ]]; then _edc_log_history; return; fi
          if [[ $words[2] == prune ]]; then
            local -a words=("${words[@]:1}")
            local CURRENT=$((CURRENT-1))
            _arguments '--older-than[이 기간보다 오래된 실행 삭제]:age' '--dir[로그 디렉터리]:directory:_directories' '--file[로그 파일]:path:_files' '--command[명령 이름]:command:_command_names -e' '--key[명령 키]:key' '--dry-run[삭제 없이 목록만]' '--yes[묻지 않고 삭제]' '-v[파일 모두 나열]'
            return
          fi
          if (( CURRENT == 2 )); then compadd history prune; fi
          _arguments -S '--stream[capture할 stream]:stream:(stdout stderr both)' '--output[append log 경로]:path:_files' '--command-display[marker에 기록할 command 범위]:mode:(full name none)' '--lock[한 번에 하나만 실행할 lock 이름이나 경로]:lock:_files' '--no-overlap[lock이 잡혀 있으면 건너뜀]' '--max-size[파일 최대 크기 MiB, 0은 회전 끄기]:MiB' '--keep-files[보관할 회전 파일 수]:count' '--restart[재시작 방식]:policy:(never on-failure always)' '--max-restarts[최대 추가 실행 횟수]:count' '--restart-delay[다음 실행 전 대기 시간]:duration' '--timeout[시도별 시간 제한, 0은 제한 없음]:duration' '--kill-after[종료 신호 뒤 SIGKILL 전 대기 시간]:duration' '1:separator:(--)' '2:command:_command_names -e' '*::command argument'
          ;;
        report)
          _arguments '--json[JSON 출력 경로]:path:_files' '--redact[민감정보 redaction]' '1:subcommand:(list show diff join)' '*:report file:_files -g "*.json"'
          ;;
        remote)
          _arguments $common \
            '--inventory[inventory YAML 경로]:path:_files' \
            '--recipe[recipe YAML 경로]:path:_files' \
            '--group[실행할 inventory group]:group:_edc_remote_groups' \
            '--connect-timeout[SSH 연결 제한 시간]:duration' \
            '--output-limit[command별 출력 byte 상한]:bytes' \
            '--parallel[동시에 실행할 host 수]:count' \
            '(-f --force)'{-f,--force}'[계획 확인 프롬프트 생략]' \
            '(-n --dry-run)'{-n,--dry-run}'[실행 계획만 출력]' \
            '(-l --list)'{-l,--list}'[inventory group과 host 출력]' \
            '1:group:_edc_remote_groups'
          ;;
        view)
          _arguments '--stats[입력 전체의 통계만 출력]' '-n[마지막 N줄]:count' '(-f -F)'{-f,-F}'[pipe에서 tail -F처럼 따라가기]' '1:file:_files'
          ;;
        cat)
          _arguments '-n[줄 번호]' '-r[하위 디렉터리 포함]' '--hidden[숨김 파일 포함]' '--no-ignore[.gitignore 무시]' '--mask[값 가리기]' '--as[형식 지정]:format:(dotenv json yaml toml ini text go python bash javascript typescript sql markdown diff)' '(-p --pager)'{-p,--pager}'[pager로 보기]' '*:path:_files'
          ;;
        file)
          _arguments $common '--full[크기 상한을 넘어 전체 읽기]' '--hash[sha256 계산과 checksums.txt 비교]' '*:path:_files'
          ;;
        pack)
          _arguments -S '(-x -l)-z[압축]' '(-z -l)-x[풀기]' '(-z -x)-l[목록 보기]' '--zstd[zstd 압축]' '--level[압축 수준]:level:(1 2 3 4 5 6 7 8 9)' '*--exclude[제외 패턴]:pattern' '--gitignore[gitignore 적용]' '-o[출력 경로]:path:_files' '--force[출력 덮어쓰기]' '--rm[변환 후 입력 삭제]' '-v[자세히 보기]' '*:path:_files'
          ;;
        find)
          _arguments -S $common '*'{-t,--type}'[파일 종류]:type:(f d l)' '--size[크기]:size' '--changed[최근 변경]:age' '(-E --regex)'{-E,--regex}'[정규식 검색]' '--no-ignore[gitignore 적용 안 함]' '--cross-mounts[다른 mount 포함]' '--layers[이미지 layer 검색]' '-0[NUL 구분]' '--workers[병렬 작업 수]:count' '--group[원격 그룹]:group:_edc_remote_groups' '--inventory[inventory 파일]:path:_files' '1:pattern or directory:_files -/ -S /' '*:path:_files -/'
          ;;
        du)
          _arguments -S $common '--top[결과 수]:count' '(-w --workers)'{-w,--workers}'[병렬 작업 수]:count' '--cross-mounts[다른 mount 포함]' '(-B --no-browse)'{-B,--no-browse}'[브라우저 생략]' '--refresh[갱신 간격]:interval' '1:path:_files'
          ;;
        snapshot)
          _arguments '--output[보고서 파일]:path:_files' '--since[조회 기간]:age' '--force[출력 덮어쓰기]' '*--du[디스크 조사 경로]:path:_files' '(-w --write --no-write)'{-w,--write}'[history DB]::path:_files' '(-w --write)--no-write[DB 기록 생략]' '--timeout[실행 제한 시간]:duration' '--redact[민감정보 가리기]'
          ;;
        compress)
          _arguments -S '--zstd[zstd 압축 사용]' '-l[압축 수준]:level:(1 2 3 4 5 6 7 8 9)' '-j[병렬 작업 수]:jobs' '(-o --rm)-c[stdout으로 출력]' '(-c)-o[출력 파일]:path:_files' '(-c)--rm[변환 후 입력 삭제]' '*:path:_files'
          ;;
        decompress)
          _arguments -S '(-o --rm)-c[stdout으로 출력]' '(-c)-o[출력 파일]:path:_files' '(-c)--rm[변환 후 입력 삭제]' '*:path:_files'
          ;;
        grep)
          _arguments '-i[대소문자 무시]' '-E[정규식]' '-n[줄 번호]' '-l[맞는 파일 이름만]' '-C[앞뒤 N줄]:count' '--code[search code]' '(-f --files)'{-f,--files}'[search file paths]' '--hidden[include hidden files]' '--no-ignore[ignore .gitignore]' '--level[이 level 이상]:level:(trace debug info warn error fatal)' '--status[HTTP status]:codes' '--since[이 시각 이후]:time' '--until[이 시각 이전]:time' '--last[최근 N건]:count' '--ordered[로그가 시간 순서]' '--index[index를 지금 만들기]' '--no-index[index를 쓰지 않기]' '--jobs[index worker 수]:count' '--verify-index[index 결과를 전체 읽기와 비교]' '1:pattern:{:}' '*:path:_files'
          ;;
        search)
          if [[ $words[3] == model ]]; then
            _arguments '1:namespace:(index model)' '2:action:(clear)'
          elif [[ $words[3] == index ]]; then
            _arguments '1:namespace:(index model)' '2:action:(init status files clear)' '--yes[authorize model download]' '*:directory:_files -/'
          else
            _arguments '1:namespace:(index model)' '2:action:(init status files clear)' '--name[search file names]' '--text[search exact text]' '--meaning[search by meaning]' '-E[regex, with --text]' '-i[ignore case, with --text]' '--hidden[include hidden files in text]' '--no-ignore[ignore .gitignore]' '(-m --limit)'{-m,--limit}'[maximum results in each section]:count' '--json[emit one JSON document]' '--yes[authorize model download]' '--web[search the web]' '--provider[search-mesh provider]:provider:(tavily exa both)' '*:query or path:_files'
          fi
          ;;
        tunnel)
          _arguments $common \
            '--file[tunnels YAML 경로]:path:_files' \
            '--name[즉석 터널 이름]:name' \
            '-L[로컬 포워딩 \[port:\]host:port]:spec' \
            '-R[원격 포워딩 port:host:port]:spec' \
            '-D[SOCKS 포트]:port' \
            '--save[즉석 터널의 정의를 저장]' \
            '--all[모든 터널]' \
            '--connect-timeout[SSH 연결 제한 시간]:duration' \
            '--ttl[자동 종료까지의 시간]:duration' \
            '1::subcommand:(list up test down)'
          ;;
        ai)
          case $words[2] in
            sessions)
              _arguments '1:subcommand:(sessions agents hooks statusline history)' '--needs[입력이 필요하거나 실패한 세션만]' '--all[종료된 세션도 포함]' '--bell[입력 요청 때 터미널 벨]' '--count[2초마다 출력할 표본 수]:count' '--json[JSON 출력 경로, stdout은 -]:path:_files'
              ;;
            agents)
              _arguments '(-f --follow)'{-f,--follow}'[새 활동을 계속 출력]' '--count[2초마다 출력할 표본 수]:count' '--json[JSON 출력 경로, stdout은 -]:path:_files' '2::agent, shell, or monitor:_edc_ai_tasks'
              ;;
            history)
              _arguments '1:subcommand:(sessions agents hooks statusline history)' '--since[세션 기간]:duration' '--project[프로젝트 이름]:name' '--tool[도구]:tool:(claude codex)' '--check[점검 근거]:check:(parallel waits failures events all)' '--turn[턴 번호]:turn' '--all[자동 실행과 시험 세션도 포함]' '--partial[끊긴 마지막 줄을 버림]' '--group[edc remote 그룹의 호스트에서 읽음]:group' '--inventory[인벤토리 파일]:path:_files' '--json[JSON 출력 경로, stdout은 -]:path:_files'
              ;;
            hooks|statusline)
              _arguments '2:action:(install uninstall)'
              ;;
            *)
              _arguments '1:subcommand:(sessions agents hooks statusline history)' '--poll[한도 조회 간격]:duration' '--count[출력할 표본 수]:count' '--json[JSON 출력 경로, stdout은 -]:path:_files'
              ;;
          esac
          ;;
        agents)
          _arguments '1:subcommand:(print install check)' '--local[저장소 루트의 파일]' '*--file[지침 파일]:path:_files' '--dry-run[쓰지 않고 출력]' '--json[JSON 출력]'
          ;;
        completion)
          _arguments '1:shell:(zsh bash groups)'
          ;;
        setup)
          _arguments '1::subcommand:(remote --list @@SETUP_KEYS@@)' '--inventory[인벤토리 파일]:path:_files' '--recipe[레시피 파일]:path:_files' '(--clear)--add[목록에 추가]' '(--clear)--remove[목록에서 제거]' '(--add --remove)--clear[키 삭제]' '*:value:{ (( ${words[(I)--clear]} )) || _files }'
          ;;
      esac
      ;;
  esac
}

# fpath에서 autoload되면 이 파일 전체가 함수 본문이므로 바로 실행한다.
if [[ $funcstack[1] == _edc ]]; then
  _edc "$@"
fi
`

const bashCompletion = `# edc completion bash 출력. source <(edc completion bash)로 읽는다.

# exits.yaml은 로컬 파일이므로 remote group의 edc 왕복 대신 grep으로 이름만 뽑는다.
# .edc/exits.yaml을 exits.yaml보다 먼저 본다(discoverRemoteFile과 같은 순서).
_edc_route_exit_names() {
  local file
  for file in .edc/exits.yaml exits.yaml; do
    if [[ -f $file ]]; then
      grep -E '^[[:space:]]*-?[[:space:]]*name:' "$file" 2>/dev/null | sed -E 's/.*name:[[:space:]]*//'
      return
    fi
  done
}

_edc_paths() {
  local candidate
  COMPREPLY=()
  while IFS= read -r candidate; do
    COMPREPLY+=("$candidate")
  done < <(compgen "$1" -- "$2")
  compopt -o filenames 2>/dev/null || :
}

_edc_log_history() {
  local index
  for ((index=3; index<COMP_CWORD; index++)); do
    case "${COMP_WORDS[index]}" in
      --dir|--file|--key|--limit|--command|--json|-dir|-file|-key|-limit|-command|-json) ((index++)) ;;
      --) COMPREPLY=(); if [[ $index -eq $((COMP_CWORD-1)) ]]; then COMPREPLY=($(compgen -c -- "$cur")); fi; return ;;
      -|[!-]*) _edc_paths -f "$cur"; return ;;
    esac
  done
  case "$prev" in
    --dir|--file|--json) _edc_paths -f "$cur"; return ;;
    --key|--limit) COMPREPLY=(); return ;;
    --command) COMPREPLY=($(compgen -c -- "$cur")); return ;;
  esac
  if [[ $cur == -* ]]; then
    COMPREPLY=($(compgen -W "--dir --file --key --command --limit --failed --follow --json --" -- "$cur"))
  else
    COMPREPLY=($(compgen -c -- "$cur"))
  fi
}

_edc_after_file_separator() {
  local index
  for ((index=2; index<COMP_CWORD; index++)); do
    case "$1:${COMP_WORDS[index]}" in
      *:--) return 0 ;;
      pack:-o|pack:--level|pack:--exclude|compress:-o|compress:-j|compress:-l|decompress:-o) ((index++)) ;;
      find:-t|find:--type|find:--size|find:--changed|find:--workers|find:--group|find:--inventory|find:--timeout|find:--json) ((index++)) ;;
      du:-w|du:--workers|du:--refresh|du:--timeout|du:--json) ((index++)) ;;
    esac
  done
  return 1
}

_edc() {
  local cur prev command index
  cur="${COMP_WORDS[COMP_CWORD]}"
  prev="${COMP_WORDS[COMP_CWORD-1]}"
  local commands="@@COMMANDS@@"
  local common="--timeout --json --verbose -v --redact"
  if [[ $COMP_CWORD -eq 1 ]]; then
    COMPREPLY=($(compgen -W "$commands" -- "$cur"))
    return
  fi
  command="${COMP_WORDS[1]}"
  case "$command" in
    pack|compress|decompress|du)
      if _edc_after_file_separator "$command"; then _edc_paths -f "$cur"; return; fi ;;
    find)
      if _edc_after_file_separator "$command"; then _edc_paths -d "$cur"; return; fi ;;
  esac
  case "$command" in
    top)
      if [[ ${COMP_WORDS[2]} == setup && $COMP_CWORD -gt 2 ]]; then COMPREPLY=(); return; fi
      case "$prev" in
        --json|--inventory|--token-file|--ca|--tls-cert|--tls-key) _edc_paths -f "$cur"; return ;;
        --group) COMPREPLY=($(compgen -W "$(edc completion groups 2>/dev/null)" -- "$cur")); return ;;
        -w|--write) if [[ $cur != -* ]]; then _edc_paths -f "$cur"; return; fi ;;
        --split) if [[ $cur != -* ]]; then COMPREPLY=($(compgen -W "all none cpu mem disk net psi" -- "$cur")); return; fi ;;
        --interface) COMPREPLY=($(compgen -W "all physical $(ls /sys/class/net 2>/dev/null)" -- "$cur")); return ;;
        --view) COMPREPLY=($(compgen -W "all cpu memory disk network pressure split" -- "$cur")); return ;;
        --panels) COMPREPLY=($(compgen -W "none cpu mem disk net psi ai events" -- "$cur")); return ;;
        --sort) COMPREPLY=($(compgen -W "cpu mem" -- "$cur")); return ;;
        --count|--interval|--process|--retain|--top|--port|--listen|--name|--host|--since|--from|--to|--limit|--step) COMPREPLY=(); return ;;
        --columns) COMPREPLY=($(compgen -W "all net net+ cpu cpu+ mem mem+ disk disk+ psi psi+ ai ai+" -- "$cur")); return ;;
      esac
      if [[ $COMP_CWORD -eq 2 && $cur != -* ]]; then COMPREPLY=($(compgen -W "setup serve" -- "$cur")); return; fi
      if [[ ${COMP_WORDS[2]} == serve && $COMP_CWORD -eq 3 && $cur != -* ]]; then COMPREPLY=($(compgen -W "install uninstall" -- "$cur")); return; fi
      if [[ ${COMP_WORDS[2]} == serve && ${COMP_WORDS[3]} == uninstall ]]; then COMPREPLY=($(compgen -W "-n --dry-run --yes" -- "$cur")); return; fi
      if [[ ${COMP_WORDS[2]} == serve && ${COMP_WORDS[3]} == install ]]; then COMPREPLY=($(compgen -W "-n --dry-run --yes --group --host --inventory --listen --token-file --name --interval --tls-cert --tls-key -w --write --record-interval --record-top --retain" -- "$cur")); return; fi
      if [[ ${COMP_WORDS[2]} == serve ]]; then COMPREPLY=($(compgen -W "--listen --token-file --name --interval --tls-cert --tls-key -w --write --record-interval --record-top --retain" -- "$cur")); return; fi
      COMPREPLY=($(compgen -W "--group --inventory --token-file --port --ca --since --from --to --limit --step --local --interactive --interval --count --auto-record --retain --top --sort --full --no-header --process --split --view --panels --columns --interface -d --detail --ebpf -w --write --json" -- "$cur")) ;;
    history)
      local history_commands="list top process overview export trend growth prune log"
      local history_flags="--run --from --to --limit --json --auto"
      if [[ $COMP_CWORD -eq 2 && $cur != -* ]]; then
        _edc_paths -f "$cur"
        local subcommand
        while IFS= read -r subcommand; do COMPREPLY+=("$subcommand"); done < <(compgen -W "$history_commands" -- "$cur")
        return
      fi
      case "${COMP_WORDS[2]}" in
        overview) history_flags="--run --from --to --json" ;;
        top) history_flags="--run --from --to --limit --json --metric --min --max" ;;
        process) history_flags="--run --from --to --limit --json --metric --min --max --process" ;;
        export) history_flags="--run --output" ;;
        trend) history_flags="--run --from --to --metric --probe --by --each --process --json" ;;
        growth) history_flags="--from --to --root --process --json" ;;
        prune) history_flags="--older-than --command --dry-run --yes --vacuum" ;;
        log) _edc_log_history; return ;;
      esac
      case "$prev" in
        --json|--output) _edc_paths -f "$cur"; return ;;
        --root) _edc_paths -d "$cur"; return ;;
        --command) COMPREPLY=($(compgen -W "top snapshot" -- "$cur")); return ;;
        --by) COMPREPLY=($(compgen -W "hour day week" -- "$cur")); return ;;
        --run|--from|--to|--process|--metric|--min|--max|--limit|--probe|--older-than) COMPREPLY=(); return ;;
      esac
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "$history_flags" -- "$cur"))
      else _edc_paths -f "$cur"; fi ;;
    watch)
      if [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "http fs" -- "$cur")); return; fi
      if [[ ${COMP_WORDS[2]} == fs ]]; then
        case "$prev" in
          --json|--rules) _edc_paths -f "$cur"; return ;;
          --driver) COMPREPLY=($(compgen -W "auto fanotify inotify" -- "$cur")); return ;;
          --event) COMPREPLY=($(compgen -W "create modify remove rename" -- "$cur")); return ;;
          --exec|--match|--exclude|--debounce|--timeout|--duration) COMPREPLY=(); return ;;
        esac
        if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "-r --recursive --event --match --exec --rules --exclude --debounce --timeout --duration --json --dry-run --smart --no-smart --driver --no-default-exclude" -- "$cur"))
        else _edc_paths -d "$cur"; fi
      else COMPREPLY=($(compgen -W "$common -i --interval --duration --expect-status" -- "$cur")); fi ;;

    info) COMPREPLY=($(compgen -W "system network disk memory process listen limits --public --timeout --verbose -v" -- "$cur")) ;;
    doctor) COMPREPLY=($(compgen -W "$common --profile --all-ips" -- "$cur")) ;;
    dns)
      if [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "lookup compare config" -- "$cur")); else COMPREPLY=($(compgen -W "$common --resolver" -- "$cur")); fi ;;
    tcp)
      if [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "check expect scan" -- "$cur")); else COMPREPLY=($(compgen -W "$common -w --wait --identify --debug -vv -vvv --diagnose -c --count -i --interval -t --peer --from --duration --until --stop-after --listen --ports --parallel" -- "$cur")); fi ;;
    tls)
      if [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "check" -- "$cur")); else COMPREPLY=($(compgen -W "$common --min-days" -- "$cur")); fi ;;
    http)
      case "$prev" in
        --body|--json) _edc_paths -f "$cur"; return ;;
        -H|--header) COMPREPLY=(); return ;;
      esac
      if [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "check" -- "$cur")); else COMPREPLY=($(compgen -W "$common --expect-status -H --header --body" -- "$cur")); fi ;;
    net)
      if [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "interfaces route ping trace mtu" -- "$cur")); else COMPREPLY=($(compgen -W "$common --max" -- "$cur")); fi ;;
    route)
      if [[ $COMP_CWORD -eq 2 ]]; then
        COMPREPLY=($(compgen -W "check switch status rollback" -- "$cur"))
      else
        case "${COMP_WORDS[2]}" in
          switch)
            case "$prev" in
              --to) COMPREPLY=($(compgen -W "$(_edc_route_exit_names)" -- "$cur")); return ;;
              --exits) _edc_paths -f "$cur"; return ;;
            esac
            if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "--to --seconds --exits --force --yes -n --dry-run $common" -- "$cur")); fi ;;
          rollback)
            case "$prev" in
              --state) _edc_paths -f "$cur"; return ;;
            esac
            if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "--state $common" -- "$cur")); fi ;;
          check|status)
            COMPREPLY=($(compgen -W "$common" -- "$cur")) ;;
        esac
      fi ;;
    change)
      if [[ $COMP_CWORD -eq 2 ]]; then
        COMPREPLY=($(compgen -W "apply status confirm rollback" -- "$cur"))
      else
        case "${COMP_WORDS[2]}" in
          apply)
            case "$prev" in
              --path|--content-file|--rules-file|--json) _edc_paths -f "$cur"; return ;;
              --kind) COMPREPLY=($(compgen -W "authorized-keys iptables" -- "$cur")); return ;;
              --seconds|--timeout) COMPREPLY=(); return ;;
            esac
            COMPREPLY=($(compgen -W "--kind --path --content-file --rules-file --seconds --yes $common" -- "$cur")) ;;
          confirm|rollback)
            if [[ $prev == --state ]]; then _edc_paths -f "$cur"; else COMPREPLY=($(compgen -W "--state $common" -- "$cur")); fi ;;
          status) COMPREPLY=($(compgen -W "$common" -- "$cur")) ;;
        esac
      fi ;;
    disk)
      if [[ $COMP_CWORD -eq 2 ]]; then
        COMPREPLY=($(compgen -W "check grow detach" -- "$cur"))
      elif [[ $cur == -* ]]; then
        case "${COMP_WORDS[2]}" in
          grow|detach) COMPREPLY=($(compgen -W "-n --dry-run --yes $common" -- "$cur")) ;;
          *) COMPREPLY=($(compgen -W "$common" -- "$cur")) ;;
        esac
      else
        _edc_paths -d "$cur"
      fi ;;
    listen) COMPREPLY=($(compgen -W "$common -b --browse -B --no-browse --tcp -u --udp --unix --all --full --watch -i --interval --duration" -- "$cur")) ;;
    audit|check|clean|ctr|events|jobs|proc|svc|where)
      case "$prev" in
        --json|--inventory) _edc_paths -f "$cur"; return ;;
        --project) _edc_paths -d "$cur"; return ;;
        --group) COMPREPLY=($(compgen -W "$(edc completion groups 2>/dev/null)" -- "$cur")); return ;;
        --provider) COMPREPLY=($(compgen -W "all aws gcp" -- "$cur")); return ;;
        --timeout|--routine|--workers|-w|--since|--count|--collector-image) COMPREPLY=(); return ;;
      esac
      local host_flags="$common"
      case "$command" in
        check) host_flags+=" --routine --group --inventory --notify" ;;
        clean) host_flags+=" --progress -w --workers --project --group --inventory" ;;
        ctr) host_flags+=" --all --collector-image" ;;
        events) host_flags+=" --since" ;;
        jobs) host_flags+=" --notify" ;;
        svc) host_flags+=" --all" ;;
        where) host_flags+=" --provider --count" ;;
      esac
      COMPREPLY=($(compgen -W "$host_flags" -- "$cur")) ;;
    alias) COMPREPLY=($(compgen -W "zsh bash --plain" -- "$cur")) ;;
    changes) COMPREPLY=($(compgen -W "$common --since" -- "$cur")) ;;
    quality) COMPREPLY=($(compgen -W "$common --server" -- "$cur")) ;;
    capture) COMPREPLY=($(compgen -W "--mode --interface --duration --count --filter --output --yes" -- "$cur")) ;;
    trace)
      if [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "@@TRACE_COMMANDS@@" -- "$cur")); return; fi
      local trace_command="${COMP_WORDS[2]}"
      local trace_common="--duration --process --container --json"
      local trace_network="$trace_common --raw --live --group-by --destination -d --detail --yes"
      local trace_database="$trace_network --slow --side --show-secrets --port"
      local trace_flags
      case "$trace_command" in
        tcp|udp) trace_flags="$trace_network" ;;
        dns) trace_flags="$trace_network --side"; [[ $OSTYPE == darwin* ]] && trace_flags+=" --interface" ;;
        arp|ndp) trace_flags="--duration --process --json --raw --live --group-by --destination -d --detail" ;;
        http) trace_flags="$trace_network --side --payload --payload=all --show-secrets --stats-only --tls --port"; [[ $OSTYPE == darwin* ]] && trace_flags+=" --tls-keylog" ;;
        mysql|redis) trace_flags="$trace_database"; [[ $OSTYPE == darwin* ]] && trace_flags+=" --tls" ;;
        postgres) trace_flags="$trace_database" ;;
        clickhouse) trace_flags="$trace_database --http-port" ;;
        socket) trace_flags="$trace_network --payload --payload=all" ;;
        drop) trace_flags="$trace_network --reason" ;;
        io) trace_flags="$trace_common --slow --device --group-by --raw -d --detail" ;;
        sched) trace_flags="$trace_common --slow --group-by --raw -d --detail" ;;
        exec) trace_flags="$trace_common --group-by --signal --raw -d --detail" ;;
        syscall) trace_flags="$trace_common --group-by --syscall --slow --errors --raw --all --files --no-files --fd-path" ;;
        priv) trace_flags="$trace_common --raw --denied" ;;
        reclaim) trace_flags="$trace_common --group-by --slow --raw" ;;
        cpu) trace_flags="$trace_common --frequency --folded --off-cpu --yes" ;;
        lock) trace_flags="$trace_common --kind" ;;
        why) trace_flags="--duration --process --port --with --out" ;;
        show) trace_flags="--group-by --process --destination --json -d --detail" ;;
        *,*) trace_flags="$trace_common --destination -d --detail --yes" ;;
        *) COMPREPLY=(); return ;;
      esac
      case "$prev" in
        --json|--folded|--tls-keylog) _edc_paths -f "$cur"; return ;;
        --out) _edc_paths -d "$cur"; return ;;
        --side) COMPREPLY=($(compgen -W "client server" -- "$cur")); return ;;
        --kind) COMPREPLY=($(compgen -W "kernel futex" -- "$cur")); return ;;
        --with) COMPREPLY=($(compgen -W "mysql postgres redis" -- "$cur")); return ;;
        --duration|--process|--container|--group-by|--destination|--slow|--port|--http-port|--device|--reason|--signal|--syscall|--errors|--frequency|--interface) COMPREPLY=(); return ;;
      esac
      if [[ $cur != -* && ( $trace_command == show || ( $trace_command == socket && $COMP_CWORD -eq 3 ) ) ]]; then
        _edc_paths -f "$cur"
      else
        COMPREPLY=($(compgen -W "$trace_flags" -- "$cur"))
      fi ;;
    log)
      if [[ $COMP_CWORD -eq 2 && $cur != -* ]]; then COMPREPLY=($(compgen -W "history prune" -- "$cur")); return; fi
      if [[ ${COMP_WORDS[2]} == prune ]]; then
        case "$prev" in
          --dir|--file) _edc_paths -f "$cur"; return ;;
          --older-than|--key) COMPREPLY=(); return ;;
          --command) COMPREPLY=($(compgen -c -- "$cur")); return ;;
        esac
        COMPREPLY=($(compgen -W "--older-than --dir --file --command --key --dry-run --yes -v" -- "$cur"))
        return
      fi
      if [[ ${COMP_WORDS[2]} == history ]]; then _edc_log_history; return; fi
      for ((index=2; index<COMP_CWORD; index++)); do
        if [[ ${COMP_WORDS[index]} == -- ]]; then
          COMPREPLY=()
          if [[ $index -eq $((COMP_CWORD-1)) ]]; then COMPREPLY=($(compgen -c -- "$cur")); fi
          return
        fi
      done
      case "$prev" in
        --stream) COMPREPLY=($(compgen -W "stdout stderr both" -- "$cur")); return ;;
        --command-display) COMPREPLY=($(compgen -W "full name none" -- "$cur")); return ;;
        --restart) COMPREPLY=($(compgen -W "never on-failure always" -- "$cur")); return ;;
        --output|--lock) _edc_paths -f "$cur"; return ;;
        --max-size|--keep-files|--max-restarts|--restart-delay|--timeout|--kill-after) COMPREPLY=(); return ;;
      esac
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "--stream --output --command-display --max-size --keep-files --restart --max-restarts --restart-delay --timeout --kill-after --lock --no-overlap --" -- "$cur")); fi ;;
    update) COMPREPLY=($(compgen -W "--check --yes --timeout" -- "$cur")) ;;
    report)
      if [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "list show diff join" -- "$cur"))
      elif [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "--json --redact" -- "$cur"))
      else _edc_paths -f "$cur"; fi ;;
    remote)
      case "$prev" in
        --inventory|--recipe|--json) _edc_paths -f "$cur"; return ;;
        --group) COMPREPLY=($(compgen -W "$(edc completion groups 2>/dev/null)" -- "$cur")); return ;;
      esac
      if [[ $cur == -* ]]; then
        COMPREPLY=($(compgen -W "$common --inventory --recipe --group --connect-timeout --output-limit --parallel -f --force -n --dry-run -l --list" -- "$cur"))
      else
        COMPREPLY=($(compgen -W "$(edc completion groups 2>/dev/null)" -- "$cur"))
      fi ;;
    view)
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "-n -f -F --stats" -- "$cur"))
      elif [[ $prev != -n ]]; then _edc_paths -f "$cur"; fi ;;
    cat)
      if [[ $prev == --as ]]; then COMPREPLY=($(compgen -W "dotenv json yaml toml ini text go python bash javascript typescript sql markdown diff" -- "$cur"))
      elif [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "-n -r --hidden --no-ignore --mask --as -p --pager" -- "$cur"))
      else _edc_paths -f "$cur"; fi ;;
    file)
      if [[ $prev == --json ]]; then _edc_paths -f "$cur"; return; fi
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "$common --full --hash" -- "$cur"))
      else _edc_paths -f "$cur"; fi ;;
    pack)
      case "$prev" in
        -o) _edc_paths -f "$cur"; return ;;
        --level) COMPREPLY=($(compgen -W "1 2 3 4 5 6 7 8 9" -- "$cur")); return ;;
        --exclude) COMPREPLY=(); return ;;
      esac
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "-z -x -l --zstd --level --exclude --gitignore -o --force --rm -v" -- "$cur"))
      else _edc_paths -f "$cur"; fi ;;
    find)
      case "$prev" in
        -t|--type) COMPREPLY=($(compgen -W "f d l" -- "$cur")); return ;;
        --group) COMPREPLY=($(compgen -W "$(edc completion groups 2>/dev/null)" -- "$cur")); return ;;
        --inventory|--json) _edc_paths -f "$cur"; return ;;
        --size|--changed|--workers|--timeout) COMPREPLY=(); return ;;
      esac
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "$common -t --type --size --changed -E --regex --no-ignore --cross-mounts --layers -0 --workers --group --inventory" -- "$cur"))
      else _edc_paths -d "$cur"; fi ;;
    du)
      case "$prev" in
        --json) _edc_paths -f "$cur"; return ;;
        --top|-w|--workers|--refresh|--timeout) COMPREPLY=(); return ;;
      esac
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "$common --top -w --workers --cross-mounts -B --no-browse --refresh" -- "$cur"))
      else _edc_paths -f "$cur"; fi ;;
    snapshot)
      case "$prev" in
        --output) _edc_paths -f "$cur"; return ;;
        --du) _edc_paths -f "$cur"; return ;;
        -w|--write) if [[ $cur != -* ]]; then _edc_paths -f "$cur"; return; fi ;;
        --since|--timeout) COMPREPLY=(); return ;;
      esac
      COMPREPLY=($(compgen -W "--output --since --force --du -w --write --no-write --timeout --redact" -- "$cur")) ;;
    compress|decompress)
      local codec_flags="-c -o --rm"
      if [[ $command == compress ]]; then codec_flags+=" --zstd -j -l"; fi
      COMPREPLY=()
      case "$prev" in
        -j) if [[ $command == compress ]]; then return; fi ;;
        -l)
          if [[ $command == compress ]]; then
            COMPREPLY=($(compgen -W "1 2 3 4 5 6 7 8 9" -- "$cur"))
            return
          fi ;;
      esac
      if [[ $cur == -* && $prev != -o ]]; then
        COMPREPLY=($(compgen -W "$codec_flags" -- "$cur"))
      else
        _edc_paths -f "$cur"
      fi ;;
    grep)
      case "$prev" in
        --level) COMPREPLY=($(compgen -W "trace debug info warn error fatal" -- "$cur")); return ;;
        -C|--status|--since|--until|--last|--jobs|--limit) COMPREPLY=(); return ;;
      esac
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "-i -E -n -l -C --code -f --files --hidden --no-ignore --level --status --since --until --last --ordered --index --no-index --jobs --verify-index" -- "$cur"))
      else _edc_paths -f "$cur"; fi ;;
    search)
      case "$prev" in
        -m|--limit) COMPREPLY=(); return ;;
        --provider) COMPREPLY=($(compgen -W "tavily exa both" -- "$cur")); return ;;
      esac
      if [[ $COMP_CWORD -eq 2 && $cur != -* ]]; then COMPREPLY=($(compgen -W "index model" -- "$cur"))
      elif [[ $COMP_CWORD -eq 3 && ${COMP_WORDS[2]} == index ]]; then COMPREPLY=($(compgen -W "init status files clear" -- "$cur"))
      elif [[ $COMP_CWORD -eq 3 && ${COMP_WORDS[2]} == model ]]; then COMPREPLY=($(compgen -W "clear" -- "$cur"))
      elif [[ ${COMP_WORDS[2]} == model ]]; then COMPREPLY=()
      elif [[ ${COMP_WORDS[2]} == index && $cur == -* ]]; then COMPREPLY=($(compgen -W "--yes" -- "$cur"))
      elif [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "--name --text --meaning -E -i --hidden --no-ignore -m --limit --json --yes --web --provider" -- "$cur"))
      else _edc_paths -f "$cur"; fi ;;
    tunnel)
      case "$prev" in
        --file|--json) _edc_paths -f "$cur"; return ;;
      esac
      if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "$common --file --name -L -R -D --save --all --connect-timeout --ttl" -- "$cur"))
      elif [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "list up test down" -- "$cur")); fi ;;
    ai)
      if [[ $prev == --json ]]; then _edc_paths -f "$cur"; return; fi
      case "$prev" in
        --tool) COMPREPLY=($(compgen -W "claude codex" -- "$cur")); return ;;
        --check) COMPREPLY=($(compgen -W "parallel waits failures events all" -- "$cur")); return ;;
      esac
      if [[ $COMP_CWORD -eq 2 ]]; then
        if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "--poll --count --json" -- "$cur")); else COMPREPLY=($(compgen -W "sessions agents hooks statusline history" -- "$cur")); fi
        return
      fi
      case "${COMP_WORDS[2]}" in
        sessions) COMPREPLY=($(compgen -W "--needs --all --bell --count --json" -- "$cur")) ;;
        agents)
          if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "-f --follow --count --json" -- "$cur"))
          else COMPREPLY=($(compgen -W "$(edc completion ai-tasks 2>/dev/null | cut -d: -f1)" -- "$cur")); fi ;;
        history) COMPREPLY=($(compgen -W "--since --project --tool --check --turn --all --partial --group --inventory --json" -- "$cur")) ;;
        hooks|statusline) if [[ $COMP_CWORD -eq 3 ]]; then COMPREPLY=($(compgen -W "install uninstall" -- "$cur")); fi ;;
        *) COMPREPLY=($(compgen -W "--poll --count --json" -- "$cur")) ;;
      esac ;;
    shell) COMPREPLY=($(compgen -W "zsh bash --no-alias" -- "$cur")) ;;
    agents)
      if [[ $prev == --file ]]; then _edc_paths -f "$cur"
      elif [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "print install check" -- "$cur"))
      else COMPREPLY=($(compgen -W "--local --file --dry-run --json" -- "$cur")); fi ;;
    completion) COMPREPLY=($(compgen -W "zsh bash groups" -- "$cur")) ;;
    setup)
      if [[ $prev == --inventory || $prev == --recipe ]]; then _edc_paths -f "$cur"
      elif [[ $COMP_CWORD -eq 2 ]]; then COMPREPLY=($(compgen -W "remote --list @@SETUP_KEYS@@" -- "$cur"))
      elif [[ ${COMP_WORDS[2]} == *.* || ${COMP_WORDS[2]} == lang ]]; then
        if [[ " ${COMP_WORDS[*]:3:COMP_CWORD-3} " == *" --clear "* ]]; then COMPREPLY=()
        elif [[ $cur == -* ]]; then COMPREPLY=($(compgen -W "--add --remove --clear" -- "$cur")); else _edc_paths -f "$cur"; fi
      else COMPREPLY=($(compgen -W "--inventory --recipe" -- "$cur")); fi ;;
  esac
}
complete -F _edc edc
`
