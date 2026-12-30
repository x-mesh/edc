[English](monitoring.md) | **한국어** · [README로 돌아가기](../README.ko.md)

# 실시간 자원 관측

[Top 임계값](#top-임계값) · [Top 대시보드](#top-대시보드) · [Top 이벤트](#top-이벤트) · [Top JSON 출력](#top-json-출력) · [다른 host에 top 제공](#다른-host에-top-제공) · [Top process 필터](#top-process-필터) · [AI 도구 사용량](#ai-도구-사용량) · [로그 읽기](#로그-읽기) · [파일 읽기](#파일-읽기) · [로그 검색](#로그-검색) · [파일 찾기](#파일-찾기)

![Live resource dashboard](media/top.png)

현재 UI 렌더러에 데모 데이터를 넣어 캡처한 화면입니다.

## Top 임계값

`edc top`은 색을 둘만 씁니다. 노란색은 경고, 빨간색은 위험입니다. 정상 값은 terminal 기본색으로 두므로 색이 붙은 값만 살피면 됩니다.

표는 load, `usr%`, `sys%`, `i/o`, `mem_%`에 색을 넣습니다. `edc top --group`도 같은 임계값을 씁니다. 대시보드는 이 값에 더해 `hot core`, `await`, `err`, `drop`, pressure 값에도 색을 넣습니다.

load 임계값은 host의 core 수를 따릅니다.

| 값 | 경고 | 위험 |
|---|---|---|
| load | 0.7 × cores | 1.0 × cores |
| usr%, sys% | 70 | 90 |
| i/o | 10 | 25 |
| mem_% | 90 | 95 |
| await | 20 ms | 50 ms |
| err, drop | 1/s | 50/s |
| psi | 10 | 25 |
| hot core | 90 | — |
| process READ, WRITE | 10 MB/s | 50 MB/s |

`hot core`는 core 하나의 사용률이므로 90부터 경고만 주고 위험 단계가 없습니다. core가 여럿이면 하나가 포화해도 host 전체에는 여유가 있습니다.

process 패널은 `READ`와 `WRITE`에 위 임계값으로 색을 넣고, `STATE` 열의 `iowait`는 노란색으로 표시합니다. process 묶음의 CPU 합은 core 하나가 바쁜 수준인 80%부터 빨간색입니다. process 묶음은 이름과 작업 디렉터리가 같은 process를 모읍니다. 한 이름이 둘 이상의 디렉터리에서 돌면 `rustc · wt-a`처럼 묶음 이름에 디렉터리의 마지막 이름을 붙이므로, 서로 다른 worktree의 빌드 두 개가 두 묶음으로 보입니다.

대시보드는 `iops`, `busy%`, `swap/s`, `steal%`, `blocked`, `queue`, 바이트·패킷·TCP 속도, `signal` 열에는 색을 넣지 않습니다. 임계값이 없거나 색 없이도 수준이 드러나는 값입니다. 집계 `busy%`는 바쁜 disk가 여럿이면 100을 넘으므로 고정 임계값이 잘못된 신호를 줍니다. `cores` 막대는 `.`, `:`, `*`, `#`로 수준을 보여 줍니다.

색을 끄려면 `NO_COLOR`를 설정합니다. 파이프와 파일에는 색이 들어가지 않습니다.

`edc info`는 disk마다 막대를 그립니다. 막대는 `mem_%`와 같은 임계값을 쓰고 한 칸이 5퍼센트입니다. 막대는 색 없이도 수준을 보여 주므로 파이프에서도 정보가 남습니다.

`edc info`는 disk 사용량을 전체 크기에서 남은 공간을 뺀 값으로 셉니다. macOS에서는 여러 APFS volume이 container 하나를 나눠 쓰므로, volume 하나의 `Used` 열만 보면 다른 volume이 차지한 공간이 빠집니다.

`edc info`는 저장 장치를 쓰는 file system만 보여 줍니다. `tmpfs`, `overlay`, `snap`이 붙이는 읽기 전용 image는 숨깁니다. 램을 쓰거나 같은 disk를 두 번 세기 때문입니다. loop device 자체는 숨기지 않으므로 직접 붙인 disk image는 그대로 나옵니다.

macOS에서 `edc`는 memory 사용량을 Mach `host_statistics64` 호출로 읽습니다. free, speculative, inactive page를 빼는데, 이는 Linux의 `MemAvailable`과 같은 기준입니다. `top`의 `PhysMem` 줄은 cache를 포함하므로 97퍼센트 위에 머뭅니다.

## Top 대시보드

stdin과 stdout이 모두 terminal이면 `edc top`은 전체 화면 대시보드를 엽니다. 대시보드에는 `--count` 제한이 필요 없습니다.

| key | 동작 |
|---|---|
| `q` | 종료 |
| `p` | 일시정지와 재개 |
| `+` | interval 늘리기 |
| `-` | interval 줄이기 |
| `1`, `c`, `m`, `d`, `n` | 전체, CPU, memory, disk, network 열로 전환. `1`이 처음 보기 |
| `s` | pressure 열로 전환 |
| `o` | process 패널을 CPU, `MEM`, I/O 순으로 정렬. 누를 때마다 기준이 바뀌고, 네 번째로 누르거나 보기를 바꾸면 보기 기준으로 돌아감 |
| `v` | 박스 화면으로 돌아가기 |
| `f` | 선택한 행의 signal 보기로 이동하고, 한 번 더 누르면 process 후보 선택. 필터가 있으면 process 보기로 전환 |
| `Tab` | 이력 탐색과 process 후보 선택 사이 이동 |
| `?` | 도움말 표시. 화살표로 스크롤하고 `Esc`로 닫기 |
| `/` | process 필터 입력: command 이름이나 PID, 쉼표로 구분 |
| `i` | interface 선택 상자: 목록과 traffic을 보고 `Space`로 체크, `a` 전체, `p` physical. `Enter`로 다음 sample부터 적용하며, `-w`로 기록하는 동안에는 쓸 수 없음 |
| `Esc` | 한 단계 뒤로: 도움말, 목록, 후보 선택을 닫고, 그다음 상세나 최고치 패널 닫기, 최신 행으로 복귀, `o`로 고른 순위 해제, 처음 보기로 복귀, 마지막으로 process 필터 해제 |
| `↑`, `↓`, `PgUp`, `PgDn`, `End` | 과거 행 선택, 한 화면씩 이동, 실시간 행 추적 재개 |
| `Enter` | 선택한 시점의 상세 표시. 후보 선택 중에는 선택한 PID에 초점 |
| `h` | 최근 60초의 load, CPU, iowait, memory 최고치를 각각 시각과 함께 표시 |
| `e` | 이벤트 목록 열기. 화살표로 고르고 `Enter`로 그 시작 시점으로 이동, `e`나 `Esc`로 닫기 |
| `[`, `]` | 이전·다음 이벤트의 시작 시점으로 이동 |

기본 표의 `signal` 열은 load, CPU, iowait, memory, disk await, network errors·drops 중 가장 심각한 항목과 추가 개수를 보여 줍니다. network errors·drops는 초당 1개부터 경고로 셉니다. 패킷 수는 network 보기에서 확인합니다. network 값은 loopback을 뺀 모든 interface의 counter를 더한 값입니다. Linux에서는 edc가 있는 network namespace의 interface를, macOS에서는 켜진 interface를 읽습니다. bridge, veth, tunnel도 더하므로 같은 packet이 둘 이상의 interface에서 셀 수 있습니다. counter는 interface마다 따로 빼므로, 두 sample 사이에 생기거나 사라진 interface는 그 구간에 더하지 않습니다. 과거 행을 선택해도 수집은 계속되며 `End`로 최신 행을 다시 따라갑니다. 수집이 잠시 실패하면 마지막 행을 유지하고 다음 interval에 다시 시도합니다.

일부 interface만 더하려면 `--interface`를 씁니다. interface 이름, glob, `physical`을 쉼표로 구분해 적습니다. `physical`은 장치가 뒤에 있는 interface를 고릅니다. Linux에서는 `/sys/class/net/<이름>/device`가 있는 interface입니다. bridge, veth, bond, VLAN, tunnel이 빠지므로 같은 packet을 NIC에서 한 번만 셉니다. `all`은 모든 interface를 더하며 기본값입니다.

```bash
edc top --interface physical
edc top --interface eth0,ens5
edc top --interface 'en*' --json -
```

선택은 표, 대시보드, JSON, `--write`, `n` 보기의 장치 쪽 drop에 모두 적용됩니다. 적은 interface 이름이 시작할 때 없으면 exit code 2로 끝납니다. glob이나 `physical`에 맞는 interface가 없으면 경고를 보입니다. 맞는 interface가 생길 때까지 byte와 packet 값은 0으로 남고, `err`와 `drop`은 `—`로 보이며, JSON의 `network_health_supported`는 `false`입니다. `--interface`를 쓰면 JSON sample마다 `interface_filter`와 `interfaces`가 붙습니다. `interfaces`에는 고른 interface 중 그 구간에 traffic이 있는 interface의 값이 들어갑니다. `edc history list`는 `INTERFACES` 열에 선택을 보입니다.

매번 같은 선택을 쓰려면 설정 파일에 `defaults.top.interface`를 둡니다. macOS에서는 `physical`을 쓸 수 없습니다. 이때는 경고를 보이고 모든 interface를 더하므로, 설정 파일 하나를 Linux와 macOS host가 함께 쓸 수 있습니다.

Linux에서는 `i/o`가 경고 수준이고 I/O를 기다리는 작업이 4개 이상이면 `signal` 열에 `blocked N`을 표시합니다. macOS에는 `i/o` 값이 없습니다. `U` 상태는 page-in 대기에서도 생기므로, macOS는 `U` 상태 process가 4개 이상이고 `await`가 경고 수준이거나 memory 압박 단계가 `warn`이나 `critical`일 때 `blocked N`을 표시합니다. macOS에서는 kernel이 memory 압박 단계를 올리면 `signal` 열에 `mem pressure warn`이나 `mem pressure critical`도 표시합니다. process 묶음도 CPU 합이 80% 이상이거나 I/O 합이 50 MB/s 이상이면 `gm (200) 100%`처럼 이름과 process 수로 경고합니다. I/O 합은 disk 보기에서만 계산하므로 묶음의 I/O 경고도 disk 보기에서만 나옵니다.

기본 표는 terminal 폭에 맞춰 열을 늘립니다. 80열보다 넓으면 다음 순서로 열을 추가합니다.

| terminal 폭 | 추가되는 열 |
|---|---|
| 84 | hot core |
| 96 | disk IOPS, `await` |
| 110 | packet in/out |
| 120 | network errors·drops |
| 125 | disk `busy` |
| 143 | CPU·memory·I/O pressure(`psi`) |
| 149 | memory swap out(`swap`) |
| 161 | listen queue overflow(`listen`), softnet drop(`soft`) |
| 167 | conntrack 사용률(`ct%`) |

`signal` 열은 13~16칸을 씁니다. 경고를 적어도 하나와 나머지 경고의 개수를 표시할 수 있는 폭입니다. 남는 폭은 다른 열이 나눠 가져서, 표가 terminal 오른쪽 끝까지 찹니다. 제목 줄도 폭에 여유가 있으면 OS 이름, memory 크기, CPU 모델을 함께 표시합니다. 제목 오른쪽 끝에는 보기와 `live` 또는 `history`를 표시하고, 폭에 여유가 있으면 edc 버전도 붙입니다. 폭이 줄면 추가한 열을 바로 뺍니다.

80열보다 좁으면 전체 보기에는 CPU, memory, load, signal을 남깁니다. 다른 보기에서도 폭에 맞지 않는 열은 뺍니다. 최소 크기는 24열·8행이며, 작은 terminal에서는 도움말을 스크롤할 수 있습니다.

`--split`을 쓰면 여러 보기를 한 화면에 동시에 봅니다. 보기마다 박스가 하나씩 생기고, 박스 안에는 그 보기의 최근 sample 표가 들어갑니다.

`--split`은 `cpu`, `mem`, `disk`, `net`, `psi` 이름을 쉼표로 이어 받으며, 적은 순서대로 박스를 배치합니다. 목록 없이 `--split`만 쓰면 다섯 박스를 모두 보이고, `--split none`은 박스 없이 단일 보기로 시작합니다. 빈 값, 모르는 이름, 중복 이름은 exit 2로 끝납니다.

설정 파일의 `defaults.top.split`에 같은 문법으로 목록을 적으면 대시보드를 매번 그 목록으로 시작합니다. 명령줄에 직접 준 `--split`이 설정 값보다 우선합니다.

박스는 적은 순서를 지킵니다. terminal 폭에 들어가는 가장 적은 줄 수를 쓰고, 그 줄 수 안에서 가장 넓은 줄이 가장 좁아지도록 박스를 나눕니다. 박스 줄들은 높이를 똑같이 나눠 가집니다. 모든 박스에서 `signal` 열을 빼고, 선택한 시각의 signal을 박스 아래 한 줄로 한 번만 보입니다. cpu 박스가 화면에 있으면 mem과 psi 박스에서 `load`를 빼고, mem 박스가 있으면 psi 박스에서 `mem%`를 뺍니다. 상세, 최고치, process 패널은 단일 보기와 같은 방식으로 그 아래에 놓입니다. 같은 줄의 박스는 같은 시각의 행을 나란히 보이므로 `time` 열은 줄의 첫 박스에만 있습니다.

선택한 행은 모든 박스가 공유합니다. 방향키와 `End`는 모든 박스를 함께 움직이고, `PgUp`과 `PgDn`은 박스 하나의 데이터 행 수만큼 이동합니다. `1`, `c`, `m`, `d`, `n`, `s`를 누르면 박스 화면을 떠나고, `v`를 누르면 돌아옵니다.

박스 하나에는 데이터 행이 3개 이상 필요합니다. 박스의 데이터 행이 그보다 적으면 첫 박스를 단일 보기로 보이고 상태 줄에 이유를 안내합니다. terminal보다 넓은 박스는 뒤쪽 열을 빼고 들어갑니다. `steal%`, `retr/s` 같은 선택 열 때문에 박스 줄이 늘어나면 박스에서 선택 열을 뺍니다. 80열·24행 terminal에서 `--split`은 CPU 보기만 보이고, 80열에서 박스 다섯 개를 모두 보이려면 약 33행이 필요합니다.

macOS에서는 `psi` 박스를 생략하고 안내를 보입니다. macOS의 memory 압박 단계는 mem 박스에 있습니다. 설정 파일에 `psi`를 적어도 오류가 아니므로 Mac과 Linux가 같은 파일을 쓸 수 있습니다.

`--split`은 대시보드에서만 동작합니다. 표를 출력하는 실행(`--count`, `--json`, 파이프, `NO_COLOR`)이나 `--process`와 함께 직접 주면 exit 2로 끝납니다. 설정 값은 그런 실행을 막지 않고, `--process`와 함께면 process 보기가 유지됩니다.

`--view`로 처음 보기를 고릅니다. `all`, `cpu`, `memory`, `disk`, `network`, `pressure`, `split`을 쓸 수 있고, `Esc`를 누르면 이 보기로 돌아옵니다. 설정 파일의 `defaults.top.view`에 적으면 매번 그 보기로 시작합니다.

`--panels`로 표 아래에 늘 보일 패널을 고릅니다. `cpu`, `mem`, `disk`, `net`, `psi`, `ai`, `events`를 쉼표로 이어 적고, `none`은 패널을 모두 뺍니다.

- `cpu`, `mem`, `disk`, `psi`는 선택한 행의 요약, 최근 60초 최고치, 그 자원을 가장 많이 쓴 process 셋을 세 줄로 보입니다. 오른쪽 process 목록은 기준 하나로만 줄 세우므로, 자원마다 상위 process를 이 패널에서 봅니다. `disk` 패널을 켜면 process별 I/O도 읽습니다. `psi` 패널은 I/O를 기다리는 process를 보이고, macOS는 PSI를 수집하지 않으므로 한 줄 안내만 보입니다.
- `net`은 선택한 행의 network limit입니다. macOS는 이 값을 수집하지 않으므로 한 줄 안내만 보입니다.
- `ai`는 `edc ai`와 같은 Claude·Codex 사용량 한도입니다. 1분마다 다시 조회합니다.
- `events`는 최근 이벤트입니다.

목록 앞의 패널이 먼저 자리를 받습니다. 패널이 들어가지 않으면 패널을 자르지 않고 통째로 숨긴 뒤 상태 줄에 `+net hidden`처럼 알립니다. 뒤의 작은 패널은 남은 줄에 들어가면 보입니다. 표는 적어도 5행, 박스는 데이터 행을 적어도 3개 남깁니다.

`a`를 누르면 `ai` 패널을 켜고 끕니다. 패널을 켜기 전에는 Claude와 Codex 정보를 읽지 않습니다. `Enter` 상세나 `h` 최고치를 연 동안에는 그 패널이 패널 자리를 씁니다.

설정 파일의 `defaults.top.panels`에 같은 문법으로 적으면 매번 그 목록으로 시작합니다. 목록을 정하지 않으면 지금 배치를 그대로 씁니다. network 보기에서 `net` 패널이 보이고, 빈자리에 이벤트가 보입니다.

`defaults.top.process_sort`에 `cpu`, `mem`, `io`를 적으면 process 목록의 처음 정렬이 됩니다. `o`로 바꾸는 동작은 그대로입니다.

`--columns`로 all 보기의 열 그룹을 고릅니다. `net`, `cpu`, `mem`, `disk`, `psi`를 보이고 싶은 순서대로 쉼표로 이어 적고, `all`은 다섯 그룹을 모두 보입니다. 그룹마다 기본 열은 늘 보이고, 폭이 남으면 열을 더 붙입니다. 그룹을 빼면 그 폭을 남은 그룹이 씁니다. 이름 뒤에 `+`를 붙이면 그 그룹의 열을 다른 그룹보다 먼저 붙입니다. 예를 들어 `--columns net+,cpu,mem`은 `hot core`보다 packet과 network 오류 열을 먼저 보입니다. 설정 파일의 `defaults.top.columns`에 적으면 매번 그 목록으로 시작합니다.

목록에 `ai`를 넣으면 `claude` 그룹과 `codex` 그룹에 두 도구의 요청이 보입니다. 행마다 직전 행 뒤부터 그 행 시각까지 들어온 요청을 세므로, 같은 줄의 다른 열과 견줄 수 있습니다. 그룹마다 `req`는 요청 수이고, `tok`은 새 입력과 출력을 더한 token으로 `edc ai`의 `total`과 같은 값입니다. prompt cache에서 읽은 token은 넣지 않고, 0은 `·`로 보입니다. Claude Code는 응답이 끝난 뒤 기록을 쓰고 edc는 2초마다 읽으므로, 가장 최근 행은 2~3초 뒤에 값이 채워집니다. `all`에는 `ai`가 들지 않고, 목록에 `ai`가 있을 때만 Claude와 Codex 대화 기록을 읽습니다.

목록에 `temp`를 넣으면 `temp` 그룹이 보입니다. `all`에는 `temp`가 들지 않습니다. 다만 macOS의 기본 배치에서는 다른 열을 다 고른 뒤 남은 폭에 `cpu`와 `gpu` 칸이 들어가면 끝에 붙입니다. 140열쯤부터 붙고, 144열쯤부터는 `max` 칸도 붙습니다. 다른 열의 자리를 빼앗지 않습니다.

- Linux에서는 `max` 열 하나이고 `48°C`처럼 보입니다. thermal zone 중 가장 높은 온도입니다. 그 zone이 CPU인지 알 수 없어 열 이름을 `max`로 썼습니다.
- macOS에서는 `cpu`, `max`, `gpu` 세 열입니다. `cpu`와 `gpu`는 SMC 온도 키의 평균이며, `cpu`는 P 코어와 E 코어 키를, `gpu`는 GPU 키를 씁니다. `max`는 P 코어와 E 코어 키(`Tp*`, `Te*`) 전체에서 가장 높은 값으로, Mac Performance Monitor가 CPU 온도로 보이는 값과 같습니다.
- 표가 좁으면 `max` 열부터 뺍니다. 이때 `cpu` 값은 `max` 값에 따라 90°C부터 노란색, 100°C부터 빨간색으로 칠합니다.
- cpu 패널 머리줄에는 `cpu 63°C max 86°C`처럼 보이고, GPU 사용률 뒤에 `gpu`가 보입니다. 머리줄이 패널 폭을 넘으면 같은 색 규칙으로 `cpu 63°C`만 보입니다.
- macOS에서는 대시보드에 이 칸이 보이거나 목록에 `temp`가 있을 때만 SMC를 읽고, 그때 표본마다 10ms쯤 더 걸립니다(M4 Max, 키 73개). `sudo`는 필요 없습니다.
- Apple은 SMC 키의 뜻을 공개하지 않습니다. edc는 Stats(exelban/stats) 키 표의 M4 행에 있는 키를 쓰며 M4 Max에서만 확인했습니다. 이 키가 하나도 없는 Mac(이전 칩, Intel Mac, 가상 머신)에서는 `cpu`와 `gpu`에 `—`가 보입니다.
- M4 Max에서 edc가 쓰는 P 코어 키는 같은 코어의 다른 P 코어 키보다 6.5~8°C 높습니다.
- M4 Max의 P 코어 키는 1초쯤마다 내용이 바뀝니다. 온도를 담을 때도 있고, 모든 키가 40.0일 때도 있고, -4나 2.5 같은 작은 값일 때도 있습니다. edc는 모든 키가 온도 범위 안이고 모두 같지는 않을 때만 P 코어 값을 쓰고, 그 밖에는 마지막 P 코어 값을 15초 동안 쓰고, 그 뒤에는 `—`를 보입니다. 그래서 `cpu` 열은 몇 초 늦을 수 있고, 시작한 뒤 처음 몇 초는 `—`입니다.

```toml
[defaults.top]
split = "net,disk"
view = "split"
panels = "net,ai,events"
process_sort = "io"
columns = "net+,cpu,mem"
```

`--view`, `--panels`, `--columns`도 `--split`처럼 대시보드에서만 동작하고, `--view`를 `--process`와 함께 주면 exit 2로 끝납니다. 설정 값은 표를 출력하는 실행을 막지 않습니다.

`edc top setup`을 실행하면 이 값들을 실제 화면을 미리 보며 고를 수 있습니다. 위쪽에는 보기, 열 그룹, 박스, 패널, process 정렬, interval 줄이 있고, 아래쪽에는 실제 sample로 그린 대시보드가 값을 바꿀 때마다 바로 바뀝니다.

- `↑`·`↓`로 줄을 고르고, `←`·`→`로 값을 바꾸거나 박스·패널 항목을 고릅니다.
- `Space`로 열 그룹, 박스, 패널을 켜고 끄고, `[`·`]`로 순서를 옮깁니다. 열 그룹 줄에서 `+`를 누르면 그 그룹의 열을 먼저 더 보입니다.
- `Tab`을 누르면 미리보기를 터미널 전체 크기로 그립니다. 배치는 저장한 뒤의 `edc top`과 같고, 상태 줄 첫 줄에만 설정 화면의 키 안내가 보입니다.
- `z`를 누르면 80×24, 120×30 크기로 바꿔 봅니다. 터미널에 들어가지 않는 크기는 건너뜁니다. 그 크기에서 숨는 패널은 패널 줄 옆에 `+net hidden at 80×24`처럼 보입니다.
- `Enter`를 누르면 저장할 `[defaults.top]` 내용을 보여 주고, `y`를 누르면 저장합니다.

`edc top setup`은 바꾼 키만 고치고 다른 키와 섹션은 그대로 둡니다. 파일 전체를 다시 쓰므로 파일 안의 주석은 남지 않습니다. 설정 화면을 연 사이에 파일이 바뀌면 저장하지 않고 exit 2로 끝나고, 저장하지 않은 변경이 있는 채로 나가면 exit 4로 끝납니다.

disk 보기에는 macOS와 Linux 모두 물리 disk의 IOPS와 평균 `await`가 추가됩니다. Linux에서는 모든 물리 disk의 합산 `busy%`와, memory 보기의 `mem%` 옆 memory pressure도 추가됩니다. 합산 `busy%`는 여러 disk가 동시에 바쁘면 100%를 넘을 수 있습니다. macOS 대시보드는 수집하지 않는 iowait, PSI, disk busy, file descriptor, listen overflow, softnet drop, conntrack, I/O 지연 열을 숨기고 도움말에 제한을 설명합니다. macOS의 memory와 pressure 보기에는 kernel의 memory 압박 단계(`kern.memorystatus_vm_pressure_level`)인 `mem lvl`이 `normal`, `warn`, `critical`로 나옵니다. CPU와 pressure 보기의 `blocked`는 `U` 상태 process 수입니다. Linux는 작업(thread)을 세므로 두 값의 단위가 다릅니다. network 보기의 interface errors·drops는 macOS와 Linux 모두 표시하며, macOS에서는 kernel의 interface 통계(`net.link.generic.ifdata`)에서 읽습니다. memory 보기의 `swap/s`는 kernel이 초당 swap으로 내보낸 byte입니다.

Linux에서는 일부 보기에 선택 열이 더 있습니다. CPU 보기의 `steal%`는 hypervisor가 다른 guest에 CPU를 내준 시간의 비율이고, `blocked`는 지금 I/O를 기다리며 멈춘 작업 수입니다. disk 보기의 `queue`는 진행 중인 I/O 요청의 평균 개수를 물리 disk마다 더한 값입니다. network 보기에는 초당 TCP 재전송 segment(`retr/s`), 보낸 RST(`rst/s`), 실패한 연결 시도(`fail/s`)가 있습니다. 선택 열은 다른 열이 모두 들어가고 `signal`에 13열 이상이 남을 때만 보입니다.

`s`는 pressure 보기입니다. macOS에서는 `mem lvl`, `blocked`, `load`, `mem%`를 보입니다. Linux에서는 CPU, memory, I/O의 `some avg10`을 퍼센트로 표시하며, 최근 10초 동안 일부 작업이 그 자원을 기다린 시간의 비율입니다. `mem full`과 `io full` 열은 memory와 I/O의 `full avg10`으로, 최근 10초 동안 실행할 수 있는 작업이 모두 동시에 기다린 시간의 비율입니다. Linux pressure 보기에는 지금 I/O를 기다리는 작업 수인 `blocked`도 `io psi` 옆에 나옵니다. CPU 보기의 `hot core`와 ASCII 막대는 코어별 사용률을 보여 주고, 24개보다 많은 코어는 앞 24개만 막대로 표시합니다.

상세 보기에는 CPU 사용률 기준 상위 세 process도 표시합니다. 목록은 관측 주기를 늘리지 않도록 최대 1초마다 백그라운드에서 갱신하며, `--write`가 없으면 대시보드에서만 수집하고 표와 필터 없는 `--json` 출력에서는 수집하지 않습니다. Linux에서는 `/proc/<pid>/stat`의 CPU tick을 직전 갱신과 비교하므로 값은 그 사이 구간의 사용률입니다. macOS에서는 `ps`가 제공하는 최근 감쇠 평균을 씁니다.

process 패널은 `PID`, `COMMAND`, `STATE`, `CPU%`, `MEM`을 보여 줍니다. 패널 폭이 넉넉하면 `MEM` 뒤에 `RSS`도 보여 줍니다. `STATE`는 `run`, `sleep`, `iowait`, `zombie`, `stop`, `trace`, `idle`, `dead`, `park` 중 하나입니다. `iowait`는 Linux의 `D` 상태로, I/O가 끝나기를 기다리며 signal로도 깨울 수 없는 상태입니다. `iowait`는 disk를 기다린다는 뜻이지, 그 process가 disk를 많이 쓴다는 증거는 아닙니다.

terminal이 60열 이상이면 `READ`와 `WRITE` 열을 붙입니다. disk 보기와 `--process`에서는 항상 붙이고, 다른 보기에서는 값이 있을 때만 붙입니다. `/proc/<pid>/io`에서 읽은, 저장 장치에 닿은 초당 byte입니다. 값을 읽지 못하면 `—`로 표시합니다. 다른 사용자의 process까지 보려면 `edc top`을 root로 실행합니다.

`MEM`은 process가 차지한 메모리입니다. macOS는 압축된 메모리까지 포함하는 physical footprint, Linux는 RSS에 swap으로 나간 양(`VmSwap`)을 더한 값입니다. RSS는 압축되거나 swap으로 나간 page를 세지 않으므로 누수로 커진 process도 RSS는 작게 보일 수 있습니다. `MEM`을 읽지 못하면 그 자리에 RSS를 흐린 색으로 보여 줍니다. macOS에서는 root나 `_windowserver`처럼 다른 사용자 소유인 process의 값을 읽지 못합니다. `sudo`로 실행하면 읽습니다.

분마다 가장 낮은 `MEM` 값이 15분 동안 오르면 `signal` 열에 `node +360.0M/12m`처럼 그 process를 표시합니다. 처음 3분의 최저값과 마지막 3분의 최저값을 비교하고, 시간은 그 두 최저값이 나온 분 사이의 간격입니다. 이 사이에 256 MiB 이상 늘어야 하고, 절반 이상의 분에서 실제로 늘어나야 합니다. 그래서 GC가 만드는 톱니나 한 번에 오른 계단은 누수로 보지 않습니다. memory 보기에서는 가장 많이 늘어난 process 하나가 크기와 상관없이 맨 앞에 오고, 늘어나는 process의 `MEM` 칸에 색이 칠해집니다. RSS로 대신한 흐린 값은 흐린 색 그대로 둡니다. 이 속도로 남은 메모리를 1시간 안에 다 쓰면 경고가 위험으로 바뀝니다. 첫 판정에는 약 15분 동안의 기록이 필요합니다. 일시정지하거나 `--interval`을 1분보다 길게 주면 기록이 비고, `edc`는 빈 구간을 건너 증가를 판정하지 않습니다.

후보 순위는 기본이 CPU, memory 보기는 `MEM`, disk 보기는 I/O입니다. `o`를 누르면 위쪽 host 열은 그대로 두고 패널 순위만 고를 수 있고, 이때 제목에 `MEM rank (o)`처럼 `(o)`가 붙습니다. I/O 순위는 다음 표본부터 모든 process의 I/O를 읽으므로 CPU는 낮고 I/O가 큰 process도 후보에 오릅니다. 다른 순위는 후보의 I/O만 읽습니다. 목록을 자르기 전에 CPU, `MEM`, `iowait` 상태 기준 상위 5개를 각각 보존하고, I/O 순위는 I/O 상위 5개도 보존합니다. 후보는 3개를 표시하고, terminal이 40행 이상이면 5개를 표시합니다.

후보 위에는 process 묶음을 최대 2줄 표시합니다. 묶음은 실행 파일 이름이 같은 process 2개 이상이며 `gm (200 procs, 150 iowait)`처럼 씁니다. 묶음 순위는 패널 순위와 같은 기준의 합(CPU, `MEM`, I/O)을 따릅니다. 묶음은 그 기준의 합이 최소값(CPU 10%, `MEM` 100 MB, I/O 1 MB/s)을 넘어야 보이고, I/O 순위에서는 `iowait` process가 있는 묶음도 보입니다. 메모리 합은 공유 page를 process마다 셀 수 있으므로 상한값이라는 뜻으로 `≤`를 붙입니다. 묶음 줄에는 PID가 없고 고를 수 없습니다.

Linux kernel은 부모가 끝난 자식을 회수할 때 자식의 I/O를 부모의 값에 더합니다. 짧게 사는 자식을 많이 띄우는 부모는 자식의 I/O까지 자기 값으로 보일 수 있으므로, 부모를 원인으로 보기 전에 자식을 확인합니다.

패널과 키 안내는 화면 맨 아래에 고정됩니다. 안내 두 줄이 한 줄에 들어가면 한 줄로 합칩니다. terminal이 145열 이상이면 process 패널은 오른쪽으로 가고, 상세·최고치 패널과 키 안내는 왼쪽에 놓입니다. 왼쪽을 쓰는 다른 패널이 없으면 왼쪽에 이벤트를 놓습니다. 89~144열에서는 이벤트를 process 패널 오른쪽에 놓습니다. `--process`를 쓰면 process 줄이 길어지므로 위아래로 쌓습니다. `Tab`으로 후보 선택에 들어가 화살표로 고른 뒤 `Enter`로 해당 PID에 초점을 맞춥니다. 후보를 고르는 동안에는 선택한 시점을 유지하고, `End`로 실시간 이력으로 돌아갑니다.

`signal` 열은 host 경고를 process CPU 후보보다 먼저 보여 줍니다. 후보가 host 경고의 원인이라고 단정하지 않습니다. process CPU는 core 하나가 100%이고, host CPU는 전체 core를 기준으로 합니다.

process 패널과 `PROCESS` 막대에는 선택한 시각을 표시합니다. host 수집이 실패하면 마지막 성공 시각을 함께 표시합니다.

interval은 200ms, 500ms, 1s, 2s, 5s, 10s, 30s, 1m 사이를 오갑니다. 일시정지를 풀면 먼저 새 기준점을 만들고, 그 다음 행부터 rate를 표시합니다.

대시보드는 이전 화면으로 빠져나가며 행을 남기지 않습니다. 대시보드를 유지하며 기록하려면 `--write <DB>`, JSON Lines로 남기려면 `--json`을 씁니다.

다음 경우에는 대시보드 대신 기존 표를 출력합니다.

- `--count`나 `--json`을 지정한 경우
- stdin이나 stdout이 terminal이 아닌 경우
- `NO_COLOR`가 설정된 경우

macOS에서 `edc`는 Mach `host_processor_info` 호출로 kernel에서 core별 CPU tick을 직접 읽고, Linux에서는 `/proc/stat`을 읽습니다. 두 운영체제 모두 모든 열이 interval을 따릅니다.

Linux에서는 `n` 화면에 conntrack 사용률(`ct%`), listen overflow/s(`listen/s`), softnet drop/s(`soft/s`)를 추가합니다. 아래 패널은 선택한 시점의 conntrack entry, TCP socket 수, listen drop·SYN cookie·conntrack drop·UDP 수신 buffer 오류와 softnet budget 초과의 초당 증가량을 보여 줍니다. `tcp_mem` 상한 대비 TCP memory page, orphan socket, TCP memory pressure 진입·메모리 부족 abort·수신 대기열 prune의 초당 증가량도 보여 주고, `/proc/net/dev`에 없는 장치 쪽 drop도 보여 줍니다. 수신 ring이 가득 차 버린 `rx_missed_errors`와 FIFO overrun인 `rx_fifo_errors`, `tx_fifo_errors`를 loopback을 뺀 namespace의 interface 전체로 더한 값입니다. `↑`/`↓`로 이전 sample을 보고, `Enter`로 그때 가장 바쁜 interface 다섯 개와 당시 설정을 펼치고, `h`로 최근 60초 최대값을 봅니다. `ct%`는 90%부터 경고, 98%부터 위험으로 표시하며 연결 실패가 확인됐다는 뜻은 아닙니다.

수집은 현재 network namespace를 기준으로 하지만 softnet 카운터와 TCP TIME_WAIT 수는 host 전체 값일 수 있습니다. TCP `CurrEstab`는 ESTABLISHED와 CLOSE_WAIT를 포함합니다. socket 수는 임시 port 사용률이 아닙니다. 카운터 읽기 실패·초기화·기준점 부재 시 rate는 `—`로 표시합니다. conntrack 상세 통계는 `/proc/net/stat/nf_conntrack`이 노출될 때 수집하며, 없으면 해당 값만 빠집니다.

`--json`의 `network_limits`에는 namespace, 설정(`settings`), 현재값(`gauges`), 누적값(`counters`), 초당 증가량(`rates`)이 들어갑니다. `counters`와 `rates`에는 `tcp_retrans_segs`, `tcp_out_rsts`, `tcp_attempt_fails`, `tcp_memory_pressures`, `tcp_abort_on_memory`, `tcp_rcv_pruned`, `nic_rx_missed`, `nic_rx_fifo`, `nic_tx_fifo`도 있습니다. `gauges`에는 `tcp_orphans`와 `tcp_memory_pages`가, `settings`에는 `net.ipv4.tcp_mem`이 있습니다. 각 값에는 `status`와 필요한 경우 `reason`이 있으며, 관측하지 못한 숫자는 생략됩니다. 파일에 저장하면 외부 도구로 실행 후 추이를 분석할 수 있습니다.

## Top 이벤트

`edc top`은 `signal` 열의 경고가 5초 이상 이어지면 이벤트로 남깁니다. 꺼졌다가 5초 안에 다시 켜진 경고는 같은 이벤트로 이어집니다. 이벤트는 최근 100개까지 메모리에만 보관하며, 대시보드를 닫으면 사라집니다.

이벤트마다 가장 나빴던 값과 그 시점에 앞선 묶음과 process를 저장합니다. 후보는 경고를 자세히 보이는 보기의 기준을 따릅니다. disk와 pressure 경고는 I/O, memory 경고는 `MEM`, 나머지는 CPU이고, network 경고에는 후보를 붙이지 않습니다. 증가 경고는 늘어나는 process를 후보로 적습니다. 후보가 원인이라고 단정하지 않습니다.

장애 하나가 여러 경고를 동시에 켜는 일이 많습니다. disk가 포화하면 `await`, `blocked`, `load`, `i/o`, `psi io`가 함께 오릅니다. 첫 이벤트에서 5초 안에 시작한 이벤트는 한 줄로 합치고, 가장 심한 경고와 나머지 개수를 `await 2034ms +4`처럼 표시합니다.

| 표시 | 뜻 |
|---|---|
| `●` | 아직 이어지는 이벤트 |
| 시각 앞의 `≤` | 첫 sample에서 이미 켜져 있던 경고. 실제 시작은 더 이를 수 있음 |
| 이력 행 시각 뒤의 `!` | 그 행에서 이벤트가 시작됨 |

아래 영역에 최근 이벤트를 표시합니다. 자리가 없으면 패널 위 한 줄에 아직 이어지는 이벤트 중 가장 심한 것을 표시합니다.

`e`를 누르면 이벤트 목록이 열립니다. 항목마다 가장 심한 경고, 함께 켜진 경고의 최고값, 후보를 보여 줍니다. `Enter`를 누르면 그 항목의 시작 시점으로 이동합니다. 이력은 500행만 보관하므로 오래된 이벤트는 요약만 남습니다. `[`와 `]`는 이전·다음 항목의 시작 시점으로 이동합니다.

## Top JSON 출력

`--json`을 쓰면 sample마다 JSON 객체를 한 줄씩 씁니다. stdout으로 보내려면 `-`를 씁니다. 경로를 주면 mode 0600으로 새 파일을 만듭니다.

```bash
edc top --count 5 --json -
```

각 줄에는 `time`, `hostname`, `cores`, 초당 byte 단위 network·disk rate, 퍼센트 단위 CPU 값, `load1`, `memory_pct`, 초당 byte 단위 `swap_out_bytes_per_s`가 들어갑니다. macOS와 Linux 모두 network errors·drops와 disk IOPS·await를 내보냅니다. Linux에서는 disk busy, PSI `some avg10`, memory·I/O PSI `full avg10`도 추가되며, `*_health_supported`, `disk_busy_supported`, `psi_supported`가 지원 여부를 표시합니다. `memory_pressure_supported`는 host가 memory 압박 단계를 알려 줬는지를 표시하고, 그때 macOS는 `memory_pressure`(`normal`, `warn`, `critical`)를 추가합니다. macOS는 열 압박 단계 `thermal`(`nominal`, `moderate`, `heavy`, `trapping`, `sleeping`)을, Linux는 CPU package가 열 때문에 속도를 낮춘 시간 비율 `cpu_throttle_pct`와 가장 높은 thermal zone 온도 `temp_c`를 추가합니다. macOS에서는 `defaults.top.columns`에 `temp`가 있으면 CPU 평균 온도를 `cpu_temp_c`로, CPU 코어 최고 온도를 `cpu_temp_max_c`로, GPU 평균 온도를 `gpu_temp_c`로 추가합니다. 기록 DB에는 `temp_c`만 남으므로 macOS 온도는 기록되지 않습니다. `gpu_busy_pct`는 가장 바쁜 GPU의 사용률이며 macOS는 IOAccelerator에서, Linux는 amdgpu의 `gpu_busy_percent`에서 읽습니다. host가 주지 않는 값은 생략합니다. cpu 패널도 같은 값을 보이며, `thermal`이 `heavy` 이상이면 경고합니다. `--json`은 표와 헤더를 없앱니다.

## 다른 host에 top 제공

`edc top serve`는 host 한 대의 sample을 HTTP로 제공합니다. `edc top --group`은 여러 host를 한 번에 읽습니다.

권한 0600인 token 파일을 만듭니다. token은 16바이트 이상이고 공백이 없어야 합니다.

```bash
umask 077; head -c 32 /dev/urandom | base64 > ~/.config/edc/top-serve.token
chmod 600 ~/.config/edc/top-serve.token
edc top serve
```

기본 token 파일은 설정 옆의 `top-serve.token`이고, 기본 수신 주소는 `:9797`입니다. sample의 `name`은 host 이름이며 `--name`으로 바꿉니다. `--listen`과 `--interval`로 주소와 sampling 간격을 바꿉니다.

기본값에서는 token과 데이터가 암호화되지 않습니다. TLS를 쓰려면 `--tls-cert`와 `--tls-key`를 함께 줍니다. 모든 host가 인증서 하나를 공유해도 됩니다. client에서는 그 인증서의 CA 파일을 `--ca`로 줍니다.

모든 요청에 `Authorization: Bearer <token>` 헤더가 필요합니다. API는 읽기 전용이며 GET만 받습니다.

| endpoint | 응답 |
|---|---|
| `/v1/sample` | `--json`과 같은 필드에 `schema_version`, `name`, `disk_space`를 더한 JSON sample 하나 |
| `/v1/stream` | server-sent events, 간격마다 `sample` 이벤트 하나 |
| `/v1/history` | 기간 안에 기록된 sample, `-w`가 있을 때만 |

`/v1/sample`과 `/v1/stream`은 process 목록 수를 정하는 `top=N`(0~100)과 `sort=cpu|mem`을 받습니다. 다른 parameter는 400입니다. 상태 코드는 token이 틀리면 401, GET이 아니면 405, 다른 경로는 404, 첫 sample 전에는 503입니다.

```bash
curl -H "Authorization: Bearer $(cat ~/.config/edc/top-serve.token)" 'http://web-1:9797/v1/sample?top=5&sort=mem'
```

`edc top --group <group>`은 inventory group의 모든 host를 읽습니다. `--inventory`는 `check --group`처럼 inventory 파일을, `--token-file`은 token 파일(기본값은 serve와 같음)을, `--port`는 serve port를 고릅니다. `--ca`를 주면 https로 연결합니다. 주소는 inventory의 `target`이고, 없으면 host 이름입니다.

```bash
edc top --group web
edc top --group web --count 1 --json -
```

terminal에서는 목록으로 엽니다. `s`로 정렬, `/`로 필터, `q`로 종료합니다. `c`를 누를 때마다 열 묶음이 `overview`, `cpu`, `mem`, `disk`, `net`, `psi` 순으로 바뀝니다. 호스트가 재지 못하는 값은 `-`로 나옵니다. 예를 들어 macOS에는 PSI가 없습니다. `overview`는 terminal이 넓으면 `edc top` all 보기와 같은 순서로 열을 더합니다. 순서는 disk IOPS와 await, 패킷, 네트워크 오류와 drop, disk busy, PSI, swap out입니다. 보이는 호스트가 모두 재지 못하는 열은 더하지 않습니다. 값은 `edc top`과 같은 임계값([Top 임계값](#top-임계값))으로 노란색(경고)과 빨간색(위험)을 칠합니다. 상태가 `ok`가 아닌 호스트는 값이 오래되었으므로 칠하지 않습니다. 위아래 화살표로 호스트를 고르고 Enter를 누르면 상세 화면이 열립니다. 상세 화면은 묶음마다 모든 값과 CPU 상위 프로세스 10개를 보여 주고, Esc를 누르면 목록으로 돌아갑니다. 이전 판 serve도 프로세스 목록을 보냅니다. `--count`나 `--json`을 주면 주기마다 host당 한 줄을 출력합니다. 마지막 주기에서 모든 host가 `ok`면 종료 코드는 0, 아니면 1입니다. DETAIL 열에 이유가 나옵니다.

`DISK 여유` 열은 로컬 파일 시스템 하나의 남은 용량과 남은 비율을 `72.5GB/8%`처럼 보입니다. 남은 비율이 가장 낮은 파일 시스템을 고르고, `마운트` 열에 그 마운트를 보입니다. 대화형 목록에서는 `마운트`가 `disk` 묶음과 상세 화면에 있습니다. 남은 용량은 `df`의 `Avail`처럼 root가 아닌 사용자가 더 쓸 수 있는 양입니다. serve는 표본마다 읽지 않고 1분에 한 번 `statfs`로 읽으며, 표본마다 마지막 값을 `disk_space`에 실어 보냅니다. 네트워크 파일 시스템은 `statfs`가 서버 응답을 끝없이 기다릴 수 있어 읽지 않습니다. FUSE, tmpfs, overlay도 읽지 않습니다. 읽기 전용 마운트는 더 차지 않으므로 세지 않습니다. `statfs`가 2초 안에 답하지 않으면 serve는 그 호출이 끝날 때까지 그 마운트를 건너뛰고, 원인 열에 마운트 이름을 적습니다. 마지막 값이 3분보다 오래되면 serve가 보내지 않으므로 열에는 `-`가 나옵니다. 이전 판 serve도 값을 보내지 않습니다. 색은 디스크 사용률 기준을 따라 90% 사용부터 노란색, 95% 사용부터 빨간색입니다.

추이는 1분마다 막대 하나를 그립니다. 막대는 그 1분 동안 받은 표본의 평균입니다. 추이 열은 최근 12분을 그립니다. 넓은 `overview`에는 `CPU TREND`가, `cpu`, `mem`, `disk`, `net` 묶음에는 대표 값의 추이가 나옵니다. CPU와 메모리는 0~100, load는 코어 수를 맨 위로 고정해 작은 변화가 크게 보이지 않습니다. disk와 network는 그래프 안에서 가장 높은 평균을 맨 위로 씁니다. 표본이 없는 분은 빈칸입니다. 추이 열의 색은 마지막 1분의 평균을 따르므로, 잠깐 튄 값으로는 칠하지 않습니다. 상세 화면은 CPU, 메모리, load, disk, network의 추이를 최대 60분까지 그리고, 그 시간의 평균과 최댓값을 보여 줍니다.

serve가 표본을 기록하면(`-w`) 화면을 열 때 `/v1/history`에서 지난 60분을 읽어 채웁니다. 기록하지 않으면 추이는 화면을 연 때부터 쌓입니다. 상세 화면 제목에 어느 쪽인지 나옵니다.

| 상태 | 뜻 |
|---|---|
| `ok` | host가 sample로 응답했습니다. |
| `unreachable` | 연결에 실패했거나 제때 응답하지 않았습니다. |
| `unauthorized` | token이 틀립니다. |
| `not_ready` | host에 아직 sample이 없습니다. |
| `schema_mismatch` | host의 `schema_version`이 다릅니다. |
| `invalid` | 본문이 올바른 sample이 아닙니다. |

기간의 기록을 읽으려면 `--group`에 `--since`, `--from`, `--to` 중 하나 이상을 줍니다. 각 host는 serve를 `-w`와 함께 실행해야 합니다.

```bash
edc top --group web --since 6h
edc top --group web --since 7d --step 6h
edc top --group web --from 2026-12-08T00:00:00Z --to 2026-12-08T06:00:00Z --json -
```

`--since`는 지금까지의 최근 기간을 읽습니다. `--from`과 `--to`는 RFC3339 시각을 받습니다. `--from`이 없으면 `--to`의 1시간 전부터, `--to`가 없으면 지금까지 읽습니다. `--since`는 `--from`이나 `--to`와 함께 쓸 수 없습니다. 기간을 주면 `--count`, `--interval`, `--interactive`, `--top`, `--sort`를 쓸 수 없습니다.

표는 host마다 한 줄입니다. `표본`은 sample 수이고, 나머지 열은 기간의 평균과 최대입니다. `DISK`는 읽기와 쓰기를, `NET`은 받기와 보내기를 더한 값입니다. 평균은 sample 값의 단순 평균이며 sample마다 다른 구간 길이로 가중하지 않습니다.

`--json`을 주면 읽는 대로 sample마다 `{"host", "state": "ok", "sample"}` 한 줄을 씁니다. `sample`은 `/v1/history`의 필드를 그대로 담습니다. host가 실패하면 그 host에 `state`와 `detail`을 담은 줄을 하나 더 씁니다. 기간 안에 sample이 없는 `ok` host는 줄이 없습니다.

일정한 길이의 구간마다 한 행을 읽으려면 `--step`을 줍니다. 각 host의 serve가 구간 값을 계산하므로 sample을 읽을 때보다 받는 데이터가 적습니다.

```bash
edc top --group web --since 24h --step 1h
```

구간은 1970-01-01 00:00 UTC부터 `--step`의 배수에서 시작합니다. `7m`처럼 하루를 나누어떨어지게 하지 않는 step이면 구간이 자정에서 시작하지 않습니다. 첫 구간과 마지막 구간은 `--from`과 `--to`에서 잘리므로 sample이 적을 수 있습니다. `--step`은 1s 이상이어야 합니다. 표는 host와 구간마다 시각순으로 한 행이고, `시작` 열은 구간의 시작을 로컬 시각으로 보여 줍니다. 실패했거나 구간이 없는 host는 상태와 원인을 담은 행이 하나 더 있습니다. `--json`을 주면 구간마다 `{"host", "state": "ok", "bucket"}` 한 줄을 씁니다. `bucket`에는 `start`, `count`, 그리고 `cpu_pct`, `memory_pct`, `load1`, `disk_bytes_per_s`, `net_bytes_per_s`마다 `avg`와 `max`가 들어갑니다. `--step`을 주면 `--limit`은 구간 수를 셉니다.

host마다 10000건을 읽으면 멈춥니다. `--limit`으로 바꿀 수 있습니다. 같은 시각의 sample은 나누지 않으므로 상한보다 조금 더 읽을 수 있습니다. 더 많으면 상태가 `truncated`이고, 그 host의 마지막 JSON 줄에 `next`가 있습니다. `next`는 host마다 다릅니다. 이때 표의 평균과 최댓값은 `next` 이전 sample만 집계한 값입니다. 전체 기간을 보려면 `--step`을 씁니다. 한 host의 나머지는 `--from`에 그 host의 `next`를 주고 다시 실행해 읽습니다.

모든 host가 `ok`나 `truncated`면 종료 코드는 0, 아니면 1입니다. 모든 host가 끝나기 전에 멈추면 1입니다. 기간을 주면 다음 상태가 더해집니다.

| 상태 | 뜻 |
|---|---|
| `no_history` | host가 `/v1/history`에 404로 답했습니다. serve가 `-w` 없이 실행 중이거나 host의 edc가 이전 판입니다. |
| `truncated` | `--limit`건(sample 또는 구간)에서 멈췄습니다. |
| `unsupported` | host가 `--step` 요청에 400으로 답했습니다. host의 edc가 이전 판입니다. |

`serve`는 `-w`를 줄 때만 SQLite에 기록합니다. 이 기록은 `edc top -w`의 기록보다 작습니다.

| 옵션 | 기본값 | 동작 |
|---|---|---|
| `--record-interval` | `10s` | 간격마다 sample 하나를 씁니다. host 값은 그 간격의 평균이고, process 값은 마지막 sampling 간격의 값입니다. |
| `--record-top` | `20` | CPU 순위와 memory 순위에서 각각 위쪽 process를 씁니다. `0`이면 process를 쓰지 않습니다. |
| `--retain` | `7d` | 하루마다 새 run을 열고, `serve`가 기록한 run 중 이 기간이 지난 것을 지웁니다. `edc top -w`의 run은 지우지 않습니다. |

이 옵션들은 `-w`가 있어야 합니다. `--record-interval`은 `--interval`보다 짧을 수 없습니다. process 하나를 따라가는 `edc history` 화면에는 그 process가 순위 안에 든 sample만 나옵니다.

`/v1/history`는 `serve -w`가 기록한 sample을 읽습니다. `-w`가 없으면 이 경로는 404입니다.

| parameter | 기본값 | 값 |
|---|---|---|
| `from` | `to`에서 1시간 전 | RFC 3339 시각, 포함 |
| `to` | 지금 | RFC 3339 시각, 포함하지 않음 |
| `limit` | `360` | 1~2000건, `step`이 있으면 구간 수 |
| `step` | 없음 | 1s 이상의 Go duration, 예: `5m` |

응답에는 `schema_version`, `name`, `from`, `to`, `samples`가 들어갑니다. 각 sample은 `/v1/sample`의 host 필드에 그 sample이 덮는 초 단위 시간 `window_s`를 더한 모양이고, process 목록은 없습니다. `serve`가 연 run의 sample만 시간순으로 돌려줍니다. 기간 안에 sample이 더 남아 있으면 `next`에 다음 요청의 `from`으로 줄 시각이 들어갑니다. 한 시각의 sample은 두 페이지로 나뉘지 않으므로, 한 시각의 sample이 `limit`보다 많을 때만 한 페이지가 `limit`을 넘습니다. `step`을 주면 `samples`는 비어 있고, 초 단위 step인 `step_s`와 sample이 있는 구간마다 한 항목인 `buckets`가 들어갑니다. 항목의 필드는 `--json`의 `bucket` 줄과 같습니다. 구간이 더 남아 있으면 `next`는 다음 구간의 시작입니다. 한 페이지는 sample을 100000건까지 읽고, 그 뒤에는 `limit`보다 구간이 적어도 다음 구간의 시작에서 끝납니다. 다른 parameter, 잘못된 시각, 1s보다 짧은 `step`, `to`보다 늦거나 같은 `from`은 400입니다.

```bash
curl -H "Authorization: Bearer $(cat ~/.config/edc/top-serve.token)" 'http://web-1:9797/v1/history?from=2026-12-08T00:00:00Z&limit=2000'
```

### serve 없이 이 머신 보기

`--local`을 더하면 이 머신을 한 행 더 보여 줍니다. `edc`가 자기 프로세스 안에서 이 머신을 측정하므로 serve가 필요 없습니다. 행 이름은 `local`이고 그룹 호스트 뒤에 붙습니다. `--group` 없이 쓰면 이 행만 나오고, inventory와 token 파일을 읽지 않습니다.

```bash
edc top --group lab --local
edc top --local --count 1 --json -
```

그룹 하나에 이 행을 늘 붙이려면 inventory의 `group_options`에 `local: true`를 둡니다. 그러면 `edc top --group lab`이 `--local` 없이도 이 행을 붙입니다. 다른 명령은 이 키를 읽지 않고, `edc setup remote`로 저장해도 이 키가 남습니다.

```yaml
group_options:
  lab:
    local: true
```

이 키를 모르는 이전 판 edc는 이 키가 있는 inventory를 읽지 못합니다.

첫 행은 표본 하나, 약 한 주기를 기다린 뒤 나옵니다. `--since`, `--from`, `--to`와 함께 쓰면 `local` 행은 이 머신의 serve 기록을 읽습니다. `edc top serve install`의 `top.db`를 먼저 보고, 없으면 `edc top serve -w`의 기본 DB를 봅니다. 둘 다 없으면 이 행은 `no_history`입니다. 이 머신이 serve도 돌리고 그룹에도 들어 있으면 두 행으로 나오며, `edc`는 둘을 합치지 않습니다.

### serve를 service로 실행

`edc top serve install`은 serve를 service로 등록해 계속 돌게 합니다. Linux에서는 부팅 때, macOS에서는 사용자가 로그인할 때 시작됩니다. `edc top serve`의 옵션을 그대로 받습니다.

| OS | service | 파일 | 기록 | log |
|---|---|---|---|---|
| Linux | root로 도는 systemd unit | `/etc/systemd/system/edc-top-serve.service` | `/var/lib/edc/top.db` | `journalctl -u edc-top-serve.service` |
| macOS | 사용자의 LaunchAgent | `~/Library/LaunchAgents/org.x-mesh.edc.top-serve.plist` | `~/Library/Application Support/edc/top.db` | `~/Library/Logs/edc/top-serve.log` |

```bash
sudo edc top serve install -n        # unit과 단계만 보이고 아무것도 바꾸지 않음
sudo edc top serve install --name web-1
edc top serve uninstall              # macOS는 sudo 없이 사용자로 실행
```

- install은 service 파일을 보여 주고 바꾸기 전에 묻습니다. `--yes`는 묻지 않고, `-n`은 아무것도 바꾸지 않습니다.
- install은 늘 기록합니다. 다른 DB를 쓰려면 `-w <경로>`를 줍니다. service는 셸의 작업 디렉터리와 `HOME`을 모르므로 unit에는 절대 경로를 씁니다.
- token 파일이 없으면 install이 권한 0600으로 무작위 token을 새로 쓰고, 값은 보이지 않습니다. 이미 있는 token 파일은 그대로 씁니다.
- `edc top --group`은 token 파일 하나로 모든 호스트를 읽습니다. 여러 호스트를 함께 읽으려면 install 전에 각 호스트에 같은 token을 두거나 `edc top serve install --group`을 씁니다.
- `--listen`에는 정해진 port를 줍니다. install은 port 0을 거절합니다.
- install은 service가 돌고 port가 열릴 때까지 기다립니다. serve가 멈추면 install은 종료 코드 1로 끝나고 log 위치를 알려 줍니다.
- install을 다시 실행하면 새 파일을 쓰고 service를 다시 시작합니다.
- service가 실행하는 파일을 `edc update`가 바꾸면 `edc update`가 service를 다시 시작합니다. [업데이트](configuration.ko.md#업데이트)를 보세요.
- Linux에서는 옵션이나 token 오류로 종료 코드 2가 나면 다시 시작하지 않습니다. macOS에서는 launchd가 10초 뒤에 다시 시작합니다.
- macOS의 agent는 사용자가 로그인해 있는 동안 돕니다. 로그인 세션 없이 SSH로만 들어왔으면 install은 파일을 쓰기 전에 멈춥니다.
- uninstall은 service를 멈추고 파일을 지웁니다. token 파일과 기록은 남깁니다.

### 그룹에 serve 설치

`edc top serve install --group <그룹>`을 내 머신에서 실행하면 inventory 그룹의 호스트마다 serve를 설치합니다. `edc remote`의 inventory와 OpenSSH 설정을 씁니다. 각 호스트에는 edc 0.109.0 이상이 있어야 합니다.

```bash
edc top serve install --group lab -n             # 계획만 보이고 아무것도 바꾸지 않음
edc top serve install --group lab                # 묻고 나서 설치
edc top serve install --group lab --host web-3   # 이 호스트만
```

edc는 호스트마다 다음 순서로 진행합니다.

1. 원격 셸의 `PATH`에서 `edc`를 찾고, 없으면 `~/.local/bin`과 `/usr/local/bin`을 봅니다. 찾은 edc의 버전과 설정 디렉터리를 읽습니다. service는 이 절대 경로를 실행합니다.
2. 내 token으로 `/v1/sample`을 읽습니다. serve가 `ok`로 답하면 그 호스트는 건너뜁니다.
3. 설정 디렉터리가 없으면 권한 0700으로 만들고, 내 token 파일을 그 안에 권한 0600의 임시 이름으로 복사합니다.
4. token을 `top-serve.token`으로 옮기고 호스트에서 `edc top serve install --yes`를 실행합니다. systemd와 launchd 중 무엇을 쓸지는 원격 edc가 정합니다. install이 실패하면 이전 token 파일을 되돌립니다.
5. `/v1/sample`을 다시 읽고 호스트마다 한 줄로 결과를 보여 줍니다.

- 계획 표에는 호스트마다 edc 경로와 버전, serve 상태, 할 일이 나옵니다. 답하기 전에는 아무것도 바꾸지 않습니다. `--yes`를 주면 묻지 않습니다.
- `--token-file`은 내 머신의 token 파일입니다. 기본값은 `edc top --group`이 읽는 파일과 같습니다.
- serve가 이미 내 token으로 답하는 호스트는 건너뜁니다. `--host`나 serve 옵션을 주면 고른 호스트에 다시 설치합니다.
- serve가 `unauthorized`로 답하면 다른 token으로 돌고 있는 것이므로 token을 바꿉니다.
- serve가 `invalid`나 `schema_mismatch`로 답하면 TLS나 다른 edc로 돌고 있을 수 있습니다. 이 serve는 바꾸지 않고 할 일을 `불가`로 둡니다. 다시 설치하려면 `--host`로 고르세요. 그러면 새 service 파일이 기존 파일을 대신합니다.
- 원격 install은 성공했지만 내 머신에서 `/v1/sample`을 읽지 못하면 결과 줄에 그렇게 나옵니다. inventory의 주소, `--listen`, 방화벽을 확인하세요. 이런 호스트에는 실행할 때마다 다시 설치합니다.
- `--listen`, `--interval`, `--record-interval`, `--record-top`, `--retain`은 원격 install에 넘깁니다. `--name`은 호스트가 하나일 때만 씁니다.
- `--tls-cert`, `--tls-key`, `-w <경로>`는 원격 호스트의 파일을 가리키므로 `--group`과 함께 쓸 수 없습니다.
- Linux에서는 SSH 사용자가 root여야 하고, macOS에서는 사용자가 로그인해 있어야 합니다.
- edc가 없거나, 오래된 edc이거나, SSH로 닿지 않는 호스트는 할 일이 `불가`로 나오고 명령은 종료 코드 1로 끝납니다.

## Top process 필터

`--process <filter>`는 process 목록을 지정한 process로 좁힙니다. filter는 쉼표로 구분한 목록입니다. 숫자는 PID와 같아야 하고, 그 밖의 항목은 command 이름의 일부와 대소문자를 가리지 않고 맞아야 합니다. 항목 하나라도 맞으면 목록에 남습니다. command 이름은 Linux에서는 kernel이 15자로 자르는 `comm`, macOS에서는 실행 파일 경로입니다.

`--process`를 주면 `Enter`로 여는 상세 패널에 맞는 process마다 최근 RSS 변화도 표시합니다. 관측값을 비교하는 방식은 [top의 최근 RSS 변화](observe-process-deltas.ko.md)에서 설명합니다.

```bash
# 대시보드: process 보기로 열리고, Enter로 가장 바쁜 process를 봅니다
edc top --process output-mesh
# JSON 줄: sample마다 processes 배열을 더합니다
edc top --process 4321,worker --json /tmp/edc-host.jsonl
```

`--process`를 주면 대시보드 제목 아래에 강조된 `PROCESS` 막대가 나옵니다. 막대에는 필터와 맞은 process들의 현재 값이 나오고, 터미널이 좁으면 뒤쪽 값부터 뺍니다. 대시보드는 process 보기로 열립니다. 행마다 한 시점에 맞은 process 묶음의 값을 보여 줍니다. 맞은 개수, CPU% 합(core 하나가 100), 메모리(`mem`), thread 수, 열린 파일 수, 초당 디스크 읽기와 쓰기입니다. `--ebpf`를 주면 run-queue 평균 대기와 block I/O 평균 지연(ms)도 보입니다. 읽지 못한 값은 `—`로 나옵니다. `1`을 누르면 host 열로, `f`를 누르면 process 보기로 돌아갑니다. `Enter`는 선택한 행에서 가장 바쁜 process를 보여 줍니다.

대시보드를 실행하는 중에도 process를 고를 수 있습니다. 행을 고르고 `f`를 누릅니다. 첫 signal이 `await 65ms`처럼 host 값이면 해당 보기를 엽니다. `f`를 한 번 더 누르거나 process signal에서 누르면 후보 선택으로 이동합니다. 화살표로 고르고 `Enter`로 해당 PID에 초점을 맞춥니다. `/`로 필터를 입력합니다. `Esc`는 후보 선택을 닫고, 선택 중이 아닐 때는 필터를 지웁니다. 다른 필터로 수집한 행의 process 값은 `—`로 나옵니다.

filter는 CPU 상위로 자르기 전에 적용하므로 CPU가 낮은 process도 맞으면 목록에 남습니다.

대시보드 상세 보기는 두 줄입니다. 첫 줄은 맞은 process 전체의 합으로, 개수, CPU, 메모리, thread, 열린 file descriptor, 디스크 I/O입니다. 둘째 줄은 CPU가 높은 세 개와 나머지 개수 `+N`입니다. 이때 `signal` 열은 맞는 process만 반영합니다.

`--json`에서는 sample에 필드 두 개가 더해집니다. `processes`는 맞는 process를 CPU가 높은 순으로 최대 50개 담습니다. `process_total`은 맞은 process 전체의 합으로 `count`, `cpu_pct`, `rss_bytes`, `memory_bytes`, `threads`입니다. CPU는 core 하나가 100%이고, 맞는 process가 없으면 `processes`는 `[]`입니다. process마다 들어가는 필드는 다음과 같습니다.

| 필드 | 뜻 |
|---|---|
| `pid`, `started` | `started`는 UTC 시작 시각입니다. PID는 재사용될 수 있어 `(pid, started)`가 process 하나를 가리킵니다. |
| `command`, `cpu_pct`, `rss_bytes` | 이름, 직전 refresh 이후 CPU, 상주 memory |
| `memory_bytes` | process가 차지한 메모리. macOS는 physical footprint, Linux는 RSS와 `VmSwap`의 합. `process_total`에서는 하나라도 읽지 못하면 빠짐 |
| `threads` | thread 수 (Linux·macOS) |
| `ppid`, `cwd` | 부모 process 번호와 작업 디렉터리. root가 아니면 다른 계정 process의 `cwd`는 빠집니다. |
| `fds` | 열린 file descriptor 수 (Linux) |
| `disk_read_bytes_per_s`, `disk_write_bytes_per_s` | 초당 disk I/O byte. Linux는 `/proc/<pid>/io`, macOS는 libproc 기준 |

`edc`가 읽지 못한 필드는 0이 아니라 빠집니다. Linux에서 `fds`와 디스크 필드는 같은 사용자거나 root여야 읽습니다. 이 값은 목록에 남은 process만 읽으므로 많이 맞는 filter도 읽는 process는 최대 50개입니다. macOS는 libproc으로 thread 수와 disk I/O를 수집하고, `fds`는 수집하지 않습니다. macOS CPU 값은 기존 `ps`의 최근 감쇠 평균을 유지합니다. 디스크 rate는 같은 process를 두 번 읽어야 나오며, 대시보드는 기준점 대기나 libproc 오류를 표시합니다. `--process`가 없으면 `--json` 출력에 이 필드들이 없습니다.

`no ev`는 eBPF 관측기가 켜져 있지만 해당 구간에 이벤트가 없었다는 뜻입니다. 지연이 0이라는 뜻은 아닙니다.

`--process`는 대시보드나 `--json`, `--write`에서 쓸 수 있습니다. 표에는 process 열이 없으므로 `edc top --process x --count 5`는 종료 코드 `2`로 멈춥니다.

### 프로세스 자원 한도 (Linux)

`--process`의 프로세스 패널은 선택한 프로세스의 FD 사용량과 soft limit을 표시합니다. 이력 행에서 `Enter`를 누르면 목록에 남은 프로세스의 자원 한도를 확인할 수 있습니다.

cgroup v2에서는 그룹 메모리 사용량과 로컬 한도, 로컬 OOM·OOM kill 횟수, 관측 구간의 CPU throttling 횟수와 시간을 표시합니다. 같은 그룹은 상세 화면에 한 번만 표시하며, 그룹 값을 프로세스별 값으로 합산하지 않습니다.

메모리 사용량에는 하위 그룹이 포함되지만 표시한 로컬 한도에는 상위 그룹의 한도가 반영되지 않습니다. OOM 횟수는 해당 그룹이 만들어진 뒤의 누적값이며 하위 그룹의 이벤트는 제외합니다. CPU throttling 값은 그룹 자체의 CPU 한도에서 발생한 값이며 상위 그룹 한도에서 발생한 값은 포함하지 않습니다.

CPU 첫 표본은 비교 기준만 수집합니다. 카운터가 감소하거나 관측이 끊기면 기준을 다시 수집합니다.

JSON에는 프로세스별 `limits.fd`와 `limits.cgroup`이 추가됩니다. 각 지표는 `status`와 필요한 경우 `reason`을 제공하며, 읽지 못한 수치는 0 대신 생략합니다. 무제한 FD·메모리 한도는 별도의 boolean 필드로 구분합니다.

미지원, 권한 부족, namespace에서 접근할 수 없는 경로, 읽기 오류를 구분합니다. cgroup v1과 macOS의 자원 한도는 미지원으로 표시합니다. 수집 기준은 [Linux cgroup v2 인터페이스](https://docs.kernel.org/admin-guide/cgroup-v2.html)를 따릅니다.

### `-d`로 CPU 대기와 I/O 지연 보기

`-d` 또는 `--detail`은 `/proc`으로는 얻을 수 없는 값을 더합니다. 맞은 process가 CPU를 기다린 시간과 block I/O에 걸린 시간입니다. `--process`가 필요합니다. Linux에서는 root나 `CAP_BPF`와 `CAP_PERFMON`, 커널 BTF도 있어야 합니다. 없으면 `edc top`은 종료 코드 `3`으로 멈추고, 지원하지 않는 호스트인지 capability가 빠졌는지 알려 줍니다. Linux 5.15와 6.17에서 시험했습니다. Linux 5.15의 `sched_switch` tracepoint는 `prev_state`를 넘기지 않으므로, 그 커널에서는 `edc`가 task 상태를 직접 읽습니다.

`--ebpf`도 같은 옵션입니다. 이전 이름을 쓰는 스크립트를 위해 남겨 두었습니다. 대시보드에서는 `--process` 없이 `-d`만 줘도 됩니다. 이때 값은 `f`나 `/`로 process를 고른 뒤부터 나옵니다. 이 옵션을 주면 `PROCESS` 막대와 process 보기에 run-queue 대기와 I/O 지연이 함께 나옵니다.

```bash
sudo edc top --process output-mesh -d
sudo edc top --process output-mesh -d --json /tmp/edc-host.jsonl
```

대시보드는 상세 보기에 세 번째 줄을 더합니다. 예: `ebpf 1s · runq 7584 avg 5.80ms p95 <16.384ms · io 704 avg 0.07ms p95 <0.256ms`. Linux에서는 이 줄 끝에 대기 시간이 긴 syscall 세 개가 붙습니다. 예: `· wait futex 1.20s epoll_wait 800.00ms read 12.00ms`. `--json`에서는 process마다, 그리고 `process_total`에 `ebpf` 객체가 붙습니다.

| 필드 | 뜻 |
|---|---|
| `window_s` | 이 개수가 다루는 시간(초). 직전 sample 이후입니다. |
| `io_supported`, `p95_supported` | 이 source가 block I/O를 세고 분포를 남기는지입니다. `ebpf`는 둘 다 `true`, `libproc`은 둘 다 `false`입니다. |
| `runq_count`, `runq_avg_ms`, `runq_p95_ms` | Linux에서는 process의 thread가 실행 가능 상태가 된 뒤 CPU를 받기까지의 횟수와 대기 시간입니다. macOS에서는 이 시간 동안의 context switch 수와 switch 한 번당 평균 대기이고 p95는 없습니다. `cpu_pct`가 낮은데 대기가 길면 CPU가 모자란 것입니다. |
| `io_ops`, `io_bytes`, `io_avg_ms`, `io_p95_ms` | process가 낸 block I/O 요청 수, byte, 요청부터 완료까지의 시간 |
| `waits` | Linux 전용입니다. 이 시간 동안 대기가 가장 긴 syscall을 최대 5개 보여 줍니다. 대기는 process의 스레드가 잠들며 CPU를 떠날 때 시작해 다시 실행될 때 끝납니다. 항목마다 `syscall`, `count`, `total_ms`가 있습니다. `-`는 page fault처럼 syscall 밖에서 기다린 대기입니다. |
| `context_switches`, `unreadable` | macOS 전용입니다. 이 시간 동안의 context switch 수(`runq_count`와 같은 값)와 macOS가 읽지 못하게 막은 process 수입니다. |

`p95`는 95번째 백분위가 든 2의 거듭제곱 구간의 위쪽 경계라서 실제 값은 그 아래입니다. 이벤트가 없으면 지연 값은 빠집니다. `process_total`은 맞은 process 전체를 합치고, p95도 합친 분포에서 구합니다. `edc`는 맞은 process 중 가장 바쁜 4096개까지 감시합니다.

- block I/O 요청은 그것을 낸 task에 속합니다. 동기 읽기, direct I/O, `fsync`는 그 process로 잡힙니다. 버퍼 쓰기는 나중에 커널 flusher가 내므로 `kworker`로 잡힙니다. 그 byte는 `disk_write_bytes_per_s`를 쓰세요.
- `edc`가 커널의 PID를 자신이 속한 PID namespace 기준으로 바꾸므로 컨테이너 안에서도 필터가 맞습니다.
- process가 나타난 뒤 첫 sample에는 `ebpf` 객체가 없습니다. `edc`가 그 process를 감시하기 시작할 때부터 세기 때문입니다.
- `ebpf` 객체의 `source`는 값을 센 방법입니다. Linux는 `ebpf`, macOS는 `libproc`입니다.
- 대기는 끝난 sample에서 셉니다. window 내내 잠든 스레드는 그 window에 더해지지 않습니다. 대기에는 깨어난 뒤 CPU를 기다린 run-queue 대기도 들어 있으므로 `waits`와 `runq_avg_ms`를 더하지 마세요. `edc`가 process를 감시하기 시작한 뒤에는, 스레드가 한 번 깨어난 다음부터 그 스레드의 대기를 셉니다.

macOS에는 scheduler와 block I/O event를 주는 공개 hook이 없습니다. 그래서 `-d`는 root 없이 libproc의 누적 counter로 CPU 대기만 셉니다. 대기 시간은 실행 가능했던 시간에서 CPU를 쓴 시간을 뺀 값이고, `runq_count`는 그동안의 context switch 수입니다. 따라서 `runq_avg_ms`는 switch 한 번당 평균 대기입니다. 분포가 없어 `runq_p95_ms`는 빠지고, I/O 값은 셀 수 없으므로 `io_*` 필드가 없습니다. 대시보드는 그 칸을 `n/a`로 보입니다. root가 아니면 macOS는 다른 사용자의 process를 읽지 못하게 막습니다. `edc`는 그 수를 `unreadable`에 세고, 맞은 process를 하나도 읽지 못했으면 `runq_*` 필드를 빼며, 대시보드에는 `root`를 보입니다. x86_64 build는 Rosetta에서 `-d`를 멈춥니다. 번역된 시계가 kernel counter와 맞지 않을 수 있기 때문이니 arm64 build를 쓰세요.

```bash
edc top --process Safari -d
```

macOS의 process `STATE`에서 `U`(uninterruptible wait)는 Linux의 `D`처럼 `iowait`로 보이고 blocked 후보에 들어갑니다.

## AI 도구 사용량

`edc ai`는 이 host에서 Claude Code와 Codex가 쓴 token을 보여 줍니다. 두 도구의 계정 한도와 reset 시각도 함께 보여 줍니다.

```bash
edc ai                      # 대시보드 (q로 종료)
edc ai --count 3            # sample 3개를 표로 출력
edc ai --count 1 --json -   # 한 줄 JSON
```

터미널에서는 대시보드를 엽니다. 표의 한 행은 한 구간이고, 구간은 10s, 1m, 5m, 1h 중 하나입니다. `+`와 `-`로 구간을 바꿉니다. `▸` 행은 아직 끝나지 않은 구간입니다. `↑`, `↓`, PgUp, PgDn, End로 24시간 기록을 오갑니다. terminal 폭이 131열 이상이면 오른쪽에 `edc ai sessions`의 세션 목록이 나오고, 그보다 좁으면 제목에 입력이 필요한 세션 수가 나옵니다. [AI 세션](#ai-세션)을 참고합니다. `Σ` 행은 최근 10분, 1시간, 24시간의 합계입니다.

token은 이 host의 로그에서 셉니다. 2초마다 새로 붙은 줄만 읽습니다.

- Claude Code: `~/.claude/projects/**/*.jsonl`. 같은 메시지는 한 번만 셉니다.
- Codex: `~/.codex/sessions`에 쌓이는 누적 token 수의 증가분입니다.

표는 이 host만 셉니다. 다른 기기나 claude.ai에서 쓴 양은 한도 비율에만 나타납니다.

`in`은 새로 보낸 입력이고, `cache`는 prompt cache에서 읽은 입력입니다. `total`은 `in + out`이고 `cache`는 넣지 않습니다. cache 읽기는 대화가 길수록 커져서 실제로 처리한 양을 가리기 때문입니다. `hit`은 `cache / (in + cache)`를 내림한 값입니다. Claude의 `in`에는 cache에 새로 쓴 token도 들어가므로, 이 token은 miss로 셉니다. 입력이 없는 구간의 `hit`은 `-`로 표시합니다. `--json`에는 소수점 한 자리의 `cache_hit_percent`가 들어가고, 입력이 없는 구간에서는 이 필드를 뺍니다. 표는 88열이 필요합니다.

한도 상자는 한도 구간마다 사용률, reset 시각, 남은 시간을 보여 줍니다.

- Codex: `codex app-server`를 띄워 묻습니다. `codex` 명령이 `PATH`에 있어야 합니다.
- Linux의 Claude: Claude Code의 `/usage`가 쓰는 API인 `https://api.anthropic.com/api/oauth/usage`를 부릅니다. 이때 `~/.claude/.credentials.json`의 token을 보냅니다. edc는 이 token을 출력하거나 저장하거나 갱신하지 않습니다.
- macOS의 Claude: Claude Code의 상태 줄이 `edc ai statusline`에 넘긴 사용량을 읽습니다. 이 절의 끝을 봅니다.

Claude 사용량 API는 공개 문서가 없고, 자주 부르면 HTTP 429로 거절합니다. 그래서 edc는 최소 5분 간격으로 부릅니다. 429를 받으면 10분, 20분, 최대 30분으로 간격을 늘립니다. 다음 조회 전까지는 저장한 값과 그 값이 얼마나 오래됐는지를 보여 줍니다.

`--poll`은 한도 조회 간격입니다. 기본값은 60s이고 30s 이상이어야 합니다. Linux의 Claude는 이와 별도로 5분 이상 간격을 지킵니다.

터미널이 아니거나 `--count` 또는 `--json`을 주면 대시보드 대신 sample을 출력합니다. `--count N`은 sample N개를 출력하고 끝나며, 0이면 멈출 때까지 계속합니다. `--json <경로|->`는 sample마다 JSON 객체 하나를 씁니다. 파일은 mode 0600으로 만듭니다.

감지한 reset은 `ai-resets.jsonl`에, 마지막 Claude 값은 `ai-claude.json`에 남깁니다. 두 파일은 history DB와 같은 디렉터리에 있습니다. 위치는 [Top 저장과 이력 조회](history.ko.md#top-저장과-이력-조회)를 봅니다.

macOS의 Claude Code는 token을 Keychain에 둡니다. edc는 Keychain을 읽지 않습니다. 대신 Claude Code가 상태 줄 명령에 넘기는 5시간·7일 한도를 씁니다. `edc ai statusline`이 이 값을 같은 디렉터리의 `ai-claude-statusline.json`에 남깁니다.

상태 줄을 연결하려면 edc를 계속 쓸 위치에 먼저 설치한 뒤 다음 명령을 실행합니다. 이 명령은 실행한 edc의 경로를 설정에 넣습니다.

```sh
edc ai statusline install
```

이 명령은 `~/.claude/settings.json`의 `statusLine.command`만 바꿉니다. 원래 명령은 그대로 실행되므로, `cship`은 `edc ai statusline -- cship`이 됩니다. 원래 파일은 `settings.json.edc-backup`에 남습니다. 되돌리려면 `edc ai statusline uninstall`을 실행합니다.

값은 Claude Code가 마지막으로 요청했을 때의 값입니다. 상자에는 경과 시간을 늘 보여 주고, 텍스트 출력은 1분 이상 지난 값에만 `updated` 줄을 더합니다. 상태 줄 입력에 요금제가 없으므로 macOS의 상자에는 요금제 이름이 나오지 않습니다.

## AI 세션

`edc ai sessions`는 이 host의 Claude Code와 Codex 세션을 한 줄씩 보여 줍니다. 사용자를 기다리는 세션을 먼저 보입니다.

```sh
edc ai hooks install            # Claude Code와 Codex에 edc hook 추가
edc ai sessions                 # terminal에서는 실시간 화면 (q로 종료)
edc ai sessions --count 1       # 한 번만 출력
edc ai sessions --needs         # 입력이 필요하거나 실패한 세션만
edc ai sessions --json -        # script나 상태 줄에 쓸 JSON
```

terminal에서 `edc ai sessions`는 화면을 열어 둔 채 2초마다 새 이벤트를 읽습니다. `↑`와 `↓`로 세션을 고르면 목록 아래에 디렉터리, terminal, process ID와 설명 전체가 나옵니다. `n`은 입력이 필요한 세션만, `a`는 종료한 세션까지 보입니다. `--bell`을 주면 세션이 입력을 요청할 때 터미널 벨을 울립니다. terminal이 아니거나 `--json`을 주면 한 번만 출력하고, `--count N`은 2초마다 N번 출력합니다. Claude Code 세션 줄 아래에는 그 세션에서 지금 도는 subagent, 백그라운드 shell, monitor가 들여 쓴 줄로 붙습니다. 판정은 `edc ai agents`와 같고, `--json`에서는 `tasks`에 들어갑니다. 이 줄도 고를 수 있고, 고른 세션이나 줄에서 Enter를 누르면 활동 화면이 열립니다. `Esc`로 돌아옵니다. `edc ai`의 오른쪽 세션 칸에도 같은 줄이 붙습니다.

값은 hook에서 옵니다. `edc ai hooks install`은 `~/.claude/settings.json`에 `edc ai hook claude`를, `~/.codex/hooks.json`에 `edc ai hook codex`를 추가합니다. 다른 hook은 그대로 둡니다. 원래 파일은 `settings.json.edc-hooks-backup`과 `hooks.json.edc-hooks-backup`에 남습니다. edc 항목만 빼려면 `edc ai hooks uninstall`을 실행합니다.

설정에는 edc 실행 파일의 전체 경로가 들어가므로, edc를 계속 둘 위치에 설치한 뒤 hook을 설치합니다.

hook은 기록 DB 옆 `ai-events.jsonl`에 한 줄씩 남깁니다. 이벤트, 세션 ID, 디렉터리와 160자 이하의 짧은 설명(프롬프트 앞부분, 응답 끝부분, 승인 요청의 명령)만 남기고, 프롬프트와 응답 원문, 도구 입력 전체는 남기지 않습니다. 파일이 8 MiB를 넘으면 `ai-events.jsonl.1`로 넘깁니다. hook은 항상 종료 코드 0으로 끝나므로 기록에 실패해도 에이전트는 멈추지 않습니다.

| 상태 | 이유 |
| --- | --- |
| `! 입력 필요 · 승인` | 에이전트가 도구 사용 승인을 기다립니다. 설명에 도구와 명령이 나옵니다. |
| `! 입력 필요 · 질문` | 마지막 응답이 질문으로 끝났거나, Claude Code가 선택지(`AskUserQuestion`)를 보였습니다. 설명에 질문이 나옵니다. |
| `! 입력 필요 · 입력` | MCP server가 입력을 요청했습니다. |
| `× 실패 · 오류` | API 오류로 턴이 멈췄습니다. |
| `▸ 작업 중` | 에이전트가 프롬프트를 처리하고 있습니다. 설명에 지금 실행 중인 도구와 걸린 시간, 또는 마지막 응답이 나옵니다. |
| `▸ 작업 중 · bg` | 본 대화는 쉬지만 그 세션의 subagent나 백그라운드 shell이 아직 돕니다. 설명에는 마지막 응답이 나오고, 도는 작업은 세션 아래 줄에 나옵니다. |
| `· 대기` | 턴이 끝났거나 프롬프트를 기다립니다. |

마지막 열은 마지막 요청의 컨텍스트 크기와 컨텍스트 창 대비 비율입니다. `edc ai sessions`에서는 앞에 5칸 막대가 붙습니다. 80% 이상은 노란색, 90% 이상은 곧 컨텍스트 압축이 일어날 수 있어 빨간색으로 보입니다. Codex는 창 크기를 기록하지만 Claude Code는 기록하지 않으므로, Claude는 200K를 넘으면 1M 창으로 추정하고 그 이하는 크기만 보입니다. `edc ai` 오른쪽 영역에는 비율만 나옵니다.

token 열은 세션이 쓴 입력과 출력 token입니다. `edc ai`의 `total`처럼 prompt cache에서 읽은 token은 넣지 않습니다. Codex는 마지막 `token_count` 이벤트의 누적값을 읽고, Claude Code는 대화 기록 전체를 한 번 읽은 뒤 새로 붙은 줄만 읽습니다. token 뒤의 `↑`는 최근 5분 동안 분당 token이 세션 평균의 1.5배를 넘었다는 뜻입니다. 작업 중인 세션의 이번 턴에 실패한 도구가 있으면 설명 앞에 `✗`와 실패 수가 붙습니다. 고른 세션에는 `model`(모델, effort, 브랜치, 권한 모드, sandbox), `context`, `turn`(턴 경과 시간, 도구 호출 수, 실패 수), `tokens`(누적, 마지막 요청, 분당 token), `error`(마지막으로 실패한 도구 결과의 앞부분) 줄이 나옵니다. 턴 시작이 마지막 256 KiB 밖에 있으면 도구 호출 수 앞에 `≥`가 붙습니다.

작업 중인 세션은 대화 기록의 마지막 256 KiB를 읽어 마지막 도구 호출, 응답, 생각 단계를 찾습니다. 찾지 못하면 프롬프트 앞부분을 보이고, 고른 세션에는 `task` 줄로 프롬프트를 보입니다.

승인한 뒤에는 턴이 끝날 때까지 hook 이벤트가 오지 않으므로, 요청 뒤에 대화 기록이 늘었으면 `작업 중`으로 보입니다. `SessionEnd` 없이 에이전트 process가 끝나면 종료한 세션으로 봅니다. process는 `SessionStart` 이벤트로만 알 수 있으므로, hook을 설치하기 전에 시작한 세션은 terminal 열에 `-`가 나오고 이벤트 없이 12시간이 지나면 숨깁니다.

Codex는 `config.toml`의 `[features]`에 `hooks = true`가 있어야 hook을 실행하고, 새 hook마다 신뢰할지 묻습니다. edc는 Codex에 승인 요청 hook을 설치하지 않으므로 Codex 세션은 질문으로 끝날 때만 `입력 필요`로 보입니다.

## AI agent

`edc ai agents`는 이 host에서 지금 도는 Claude Code 작업을 보여 줍니다. 실행 중인 세션마다 그 세션이 띄운 subagent와 백그라운드 shell을 아래에 묶어 보입니다. 백그라운드 shell은 Claude Code가 `run_in_background`로 실행한 Bash 명령입니다.

```sh
edc ai agents                   # terminal에서는 실시간 화면 (q로 종료)
edc ai agents --count 1         # 한 번만 출력
edc ai agents a5f19b            # 세션, agent, shell 하나의 활동
edc ai agents bjfk162ua -f      # shell이 끝날 때까지 출력을 따라감
edc ai agents a5f19b --json -   # 활동 한 줄마다 JSON 객체 하나
```

edc는 `~/.claude/projects/`의 대화 기록을 읽습니다. `CLAUDE_CONFIG_DIR`을 설정했으면 그 디렉터리를 읽습니다. hook은 필요 없습니다. 목록에는 지금 도는 작업만 보이고, 끝난 agent와 shell은 목록에서 빠집니다.

| 줄 | 실행 중으로 보는 조건 |
| --- | --- |
| `● 세션` | 본 대화가 턴 중간입니다. `AskUserQuestion`의 답을 기다리면 실행 중이 아닙니다. 본 대화는 쉬고 agent나 shell만 돌면 `대기`로 보입니다. |
| `◆ agent` | 마지막 응답이 도구를 호출했거나, agent가 띄운 백그라운드 shell이 아직 돕니다. `killed` 알림을 받으면 멈춘 것으로 봅니다. |
| `$ shell` | 대화 기록에 시작이 남았고, 출력이 `[exited with code N]`이나 `[killed]`로 끝나지 않았습니다. 완료 알림을 받아도 끝난 것으로 봅니다. |
| `◷ monitor` | Claude Code가 `Monitor` 감시를 걸었고, 끝 알림이나 `[Monitor expired …]` 이벤트가 아직 없습니다. `timeout_ms`가 지나도 끝난 것으로 봅니다. 남은 시간과 마지막 이벤트가 함께 나옵니다. |

`TaskStop` 결과가 가리키는 shell과 monitor는 바로 끝난 것으로 봅니다. 마지막으로 기록한 시각으로 짐작하지 않습니다. shell은 출력 없이 몇 분씩 돌 수 있기 때문입니다. `edc ai hooks`를 설치했으면 process가 끝난 세션의 작업도 뺍니다. hook이 없으면 Claude Code가 정상으로 닫히지 않은 세션의 작업이 24시간 동안 목록에 남을 수 있습니다.

ID 인자에는 agent, shell, monitor ID의 일부, 세션 ID, Claude Code의 `tasks/<id>.output` 경로를 줄 수 있고, 끝난 작업도 찾습니다. 인자가 여럿에 맞으면 앞의 10개를 보이고 상태 2로 끝납니다.

활동 한 줄은 시각으로 시작합니다. `▶`는 지시, `·`는 응답, `✗`는 실패한 도구 호출, `│`는 shell 출력 한 줄, `■`는 멈췄다는 뜻입니다. 도구 줄에는 도구와 대상이 나오고, Bash는 명령 앞에 설명이 옵니다. 한 줄은 160자까지만 남기고, `✗` 줄에는 실패한 결과의 앞부분이 나옵니다. thinking 내용과 도구 입력 전체, 성공한 도구 호출의 출력은 보이지 않습니다. 세션은 대화 기록의 마지막 256 KiB부터, shell은 출력의 마지막 64 KiB부터 읽고 escape 문자를 지웁니다. `-f`는 새 줄을 따라갑니다. shell은 종료 줄에서 멈추고, 세션과 agent는 다시 시작할 수 있어 Ctrl-C를 누를 때까지 따라갑니다.

실시간 화면에서는 `↑`와 `↓`로 줄을 고르고 Enter로 활동을 엽니다. 활동 화면은 작업이 끝나도 열려 있습니다. `↑`, `PgUp`, `Home`으로 앞 줄을 보고, `End`로 다시 따라가며, `Esc`로 목록에 돌아갑니다.

## AI 세션 기록 분석

`edc ai history`는 끝난 Claude Code와 Codex 세션의 기록을 다시 읽습니다. "왜 병렬로 실행하지 않았나", "어디서 기다렸나", "같은 실패가 반복됐나"에 근거와 함께 답합니다. 이 host의 `~/.claude/projects`와 `~/.codex/sessions`를 읽고, `CLAUDE_CONFIG_DIR`을 설정했으면 그 디렉터리를 읽습니다. edc는 어떤 것도 밖으로 보내지 않고 기록을 바꾸지 않습니다.

```sh
edc ai history --since 7d                    # 최근 7일의 세션 목록
edc ai history 603d6895                      # 세션 하나의 활동과 판정
edc ai history 603d6895 --check parallel     # 검사 하나의 근거
edc ai history 603d6895 --turn 611           # 턴 하나와 도구 호출
edc ai history --project astar --check failures --json -
```

목록에는 `--since`(기본 `7d`) 안에 바뀐 세션이 나옵니다. `--project NAME`과 `--tool claude|codex`로 거릅니다. 열은 `session`(ID 앞 8자), `tool`, `project`, `last`, `turns`, `tools`, `par`, `wait`, `compact`, `size`입니다.

- `par`는 도구 step 중 호출 2개 이상이 한꺼번에 실행된 step의 비율입니다.
- `wait`는 step이 도구와 agent를 기다린 시간입니다.
- `compact`는 컨텍스트 압축 횟수입니다.

턴은 사용자가 입력한 프롬프트에서 시작합니다. 작업 알림, 명령 래퍼, 압축 요약 줄은 턴을 시작하지 않습니다. step은 assistant 응답 하나와 그 응답의 도구 호출입니다. Claude Code 기록에서는 `message.id`가 같은 줄이 한 step이고, Codex 기록에서는 출력 없이 이어진 호출이 한 step입니다. 도구 step은 호출이 1개 이상인 step입니다.

`--all`이 없으면 두 종류의 세션을 숨깁니다. 자동 세션은 `claude -p`나 Claude Agent SDK(entrypoint `sdk-cli`), `codex exec`가 만든 세션입니다. 탐침 세션은 직접 입력한 프롬프트가 2개 미만이고 도구 호출이 5개 미만인 세션입니다. 머리 줄에 숨긴 개수가 나옵니다. subagent 기록은 부모 세션이 포함하므로 세션으로 나열하지 않습니다.

6자 이상의 세션 접두어를 주면 세션 하나를 엽니다. 화면은 세 부분입니다. SESSION은 ID, 도구, 프로젝트, 기간, 파일, 크기를 보입니다. ACTIVITY는 `user`, `tools`, `par`, `wait`, `compact` 줄을 최대 60칸의 시간 축에 그립니다. FINDINGS는 검사마다 한 줄이며 `✓`(ok), `!`(warn), `✗`(fail)로 표시합니다. 접두어가 기록 여러 개에 맞으면 후보를 10개까지 보이고 종료 코드 2로 끝납니다.

`--check parallel|waits|failures|events|all`은 검사 하나 또는 넷 모두의 근거를 보입니다. 근거마다 세션 기록의 줄 번호가 붙습니다. `--turn N`은 N번째 턴의 프롬프트와 step별 호출을 보입니다.

| 검사 | warn | fail |
| --- | --- | --- |
| `parallel` | 센 도구 step이 20개 이상이고 그중 호출 2개 이상인 step이 20% 미만 | 없음 |
| `waits` | 호출 하나가 5분 이상 걸림 | 없음 |
| `failures` | 실패한 호출이 있음 | 같은 오류 문구가 3번 이상 |
| `events` | 거부된 호출이 있음 | 없음 |

`failures`는 오류 문구를 다듬어 첫 줄만 취하고 숫자 연속을 `#`로 바꾼 뒤 셉니다. `waits`는 step마다 기다린 시간을 합하며, 결과가 없는 호출은 시간에 넣지 않습니다. `parallel`은 "병렬", "parallel"처럼 병렬을 요청한 프롬프트 뒤 3턴 안에 나온 병렬 step의 수도 함께 보입니다. 에이전트가 왜 그렇게 했는지는 기록에 없으므로 문구에도 그렇게 씁니다. `events`는 백그라운드 호출, 거부된 호출, 압축 횟수를 셉니다.

REPL 스크립트는 판정하지 않습니다. Claude Code는 `REPL` 호출 하나 안에서 도구를 여러 번 부를 수 있고, 기록에는 그 호출이 겹쳤는지 나오지 않습니다. `parallel`은 REPL 호출만 든 step을 비율에서 뺍니다. REPL step이 도구 step의 절반을 넘으면 ok로 두고 "not judged" 문구를 냅니다. 이 문구를 좋은 결과로 읽으면 안 됩니다.

Codex 기록에는 승인과 거부 이벤트가 없습니다. Codex에서 `events`는 거부가 기록에 없다고 쓰고, summary에 `denied_calls`가 나오지 않습니다.

세션이 아직 쓰는 중이거나 줄 중간에서 끝났으면 마지막 줄을 읽을 수 없습니다. 이름을 준 세션은 종료 코드 2로 끝나며 바이트 위치와 `--partial` 명령을 알려 줍니다. `--partial`을 주면 잘린 줄을 버리고 `status`를 `partial`로 둡니다. 목록은 늘 잘린 줄을 버리고 그 행에 `partial`을 표시합니다. 읽을 수 없는 파일은 오류가 붙은 행이 되고 나머지 행은 그대로 나옵니다.

다른 host의 세션은 `--group NAME`으로 읽습니다. `--inventory FILE`은 inventory 파일을 지정하며, 없으면 `edc find --group`과 같은 순서로 inventory를 찾습니다. `--inventory`는 `--group` 없이 쓸 수 없습니다. edc는 각 host에서 같은 인자로 `edc ai history`를 SSH로 실행하고 그 JSON을 읽습니다. host마다 상태가 붙습니다.

| 상태 | 뜻 |
| --- | --- |
| `ok` | host가 보고서를 돌려줬습니다. |
| `absent` | host에 이 ID의 세션이 없습니다. |
| `unsupported` | host의 edc가 오래되어 `ai history`가 없습니다. |
| `missing` | host에 edc가 없습니다. |
| `unreachable` | SSH에 실패했습니다. |
| `timeout` | host가 60초 안에 답하지 않았습니다. |
| `truncated` | 출력이 8 MiB를 넘어 읽지 않았습니다. |
| `failed` | 그 밖의 실패이며 `detail`에 stderr 첫 줄이 나옵니다. |

`ok`나 `absent`가 아닌 host가 하나라도 있으면 `status`는 `partial`입니다. 텍스트 출력은 host마다 블록 하나를 냅니다.

`--json <path|->`는 JSON을 씁니다. 경로를 주면 권한 0600으로 파일을 만듭니다. 텍스트 출력은 문구가 바뀔 수 있으므로 파싱하지 않습니다.

| 출력 | 필드 |
| --- | --- |
| 목록 | `schema_version`, `status`, `tool`, `since`, `sessions`, `hidden`, `summary` |
| 세션 하나 | `schema_version`, `status`, `tool`, `session`, `summary`, `findings` |
| `--check` | 세션 필드와, 모든 도구 step의 `line`, `turn`, `step`, `calls`, `tools`, `wait_ms`를 담은 `steps` |
| `--turn` | 세션 필드와, step과 호출을 담은 `turn` |
| `--group` | `schema_version`, `status`, `tool`, `group`, `inventory`, `hosts` |

`status`는 `ok`, `partial`, `error` 중 하나입니다. 오류에는 `code`, `text`, `cause`, `next`를 담은 `error`가 붙습니다. `summary`에는 `turns`, `steps`, `tool_steps`, `tool_calls`, `parallel_steps`, `parallel_share`, `repl_calls`, `repl_inner_calls`, `wait_ms`, `compactions`, `failed_calls`, `denied_calls`, `background_calls`가 들어 있습니다. finding은 `kind`, `level`(`ok`, `warn`, `fail`), `text`, `evidence`(`file`, `line`, `turn`, `step`), 다음 명령 목록 `next`를 가지며, `text`는 영어입니다.

| 종료 코드 | 뜻 |
| --- | --- |
| 0 | `fail` 수준의 finding이 없습니다. |
| 1 | 보고서를 썼고 `fail` finding이 있습니다. edc 오류가 아니라 세션의 상태입니다. |
| 2 | 사용법 오류, 모르는 세션, 모호한 접두어, 읽을 수 없는 기록입니다. `--group`에서는 보고서를 낸 host가 없을 때도 2입니다. |

목록은 0이나 2로만 끝납니다. `edc agents install`은 이 명령을 에이전트의 지침 파일에 추가합니다. [AI agent 지침](configuration.ko.md#agents)을 보십시오.

## 로그 읽기

`edc view <file>`은 로그를 색으로 읽습니다. 터미널에서는 파일 끝에서 화면을 열고, 파일이 늘어나면 새 줄을 따라갑니다. `-f`는 필요 없습니다.

```bash
# 화면: 마지막 10,000줄, 이후 새 줄
edc view /var/log/nginx/access.log
# 화면과 통계에 더 많은 줄을 보관
edc view -n 50000 app.log
# 다른 명령의 출력 읽기
kubectl logs -f deploy/api | edc view
# pipe: 바이트를 그대로 내고, -f는 tail -F처럼 따라감
edc view -f app.log | grep timeout
```

`edc view`는 다섯 가지 형식을 읽습니다. 형식은 처음 줄들을 보고 정합니다.

| 형식 | 예 | 색 |
| --- | --- | --- |
| access | nginx와 Apache의 common, combined 로그, 요청을 따옴표 없이 적고 본문을 붙인 변형 | status 범주, 시각은 회색, JSON-RPC method는 청록 |
| json | 줄마다 JSON 객체 하나 | level, 시각은 회색, 나머지 키는 `key=value` |
| level | `2026-10-26 10:00:00 ERROR message` | level 낱말, 시각은 회색 |
| syslog | `2026-10-27T06:12:36+00:00 host sshd[1]: message` 또는 `Oct  7 06:12:36 host sshd[1]: message` | 프로그램은 청록, 시각과 host는 회색, 메시지의 낱말 하나 |
| goloop | `D\|20260713-02:58:06.638211\|c248\|1\|CS\|syncer.go:210 message` | level 글자, module은 청록, 시각과 위치는 회색 |

JSON-RPC 노드 앞의 nginx는 요청을 따옴표 없이 적고 요청 본문과 처리 시간을 붙이는 일이 많습니다: `127.0.0.1 127.0.0.1  [28/Aug/2026:10:54:19 +0900] POST /api/v3 HTTP/1.1 400 106  "curl/7.81.0"  {"method":"icx_sendTransaction"} HTTP/1.1 0.005`. `edc view`는 이 줄을 access 형식으로 읽습니다. JSON 본문의 `method`는 청록으로 칠하고, path만으로는 무엇을 요청했는지 알 수 없으므로 상위 path에서는 `/api/v3 icx_sendTransaction`처럼 path 뒤에 붙입니다. 상세 화면에는 `body`, `rpc method`, `request time`이 나옵니다.

level은 `ERROR`, `WARN`처럼 대문자 낱말이거나 `level=` 값이어야 합니다. 본문에 나온 소문자 "error"는 level로 보지 않습니다. level 형식에서 level이 없는 줄은 바로 위 줄에 속합니다. 그래서 stack trace가 오류 줄과 함께 묶입니다. `2026-11-12 13:51:11.258 ERROR --- [main] c.e.Job : failed` 같은 Spring Boot 줄도 level 형식으로 읽고, logger가 상위 프로그램이 됩니다.

syslog 형식은 `auth.log`, `syslog`, `journalctl` 출력을 읽습니다. 이 줄에는 level이 없으므로 메시지의 낱말로 level을 정합니다. `error`, `fail`, `failed`, `failure`, `invalid`, `refused`, `denied`, `fatal`, `panic`, `segfault`는 오류이고, `warning`, `warn`, `timeout`, `timed out`, `deprecated`는 경고입니다. `accepted`와 `success`는 초록으로 칠하고 level은 두지 않습니다. 메시지에 대문자 level 낱말이 있으면 그것을 씁니다. 소문자 낱말이 level을 정하는 형식은 이것뿐입니다. sshd가 적는 `from` 뒤의 주소는 상위 client가 되고, 패널은 상위 프로그램도 보입니다.

goloop 형식은 ICON goloop 노드의 로그입니다. level 글자(`P`, `F`, `E`, `W`, `I`, `D`, `T`), 시각, wallet, chain id, module을 `|`로 잇고, 그 뒤에 소스 위치와 메시지가 옵니다. module은 상위 프로그램이 됩니다. panic 뒤의 stack trace처럼 level 글자로 시작하지 않는 줄은 바로 위 줄에 속합니다.

↑나 PgUp을 누르면 목록이 멈추고, 머리 줄에 `paused`와 새 줄 수가 나옵니다. End, `l`, Esc를 누르면 다시 따라갑니다. `n`은 다음 오류 줄로, `N`은 이전 오류 줄로 갑니다. 오류 줄은 level이 `error`나 `fatal`이거나 status가 5xx인 줄입니다. 새 줄을 따라가는 중이면 두 키 모두 가장 최근 오류로 갑니다. filter가 있으면 filter에 맞는 줄에서만 찾습니다. `/`로 filter를 걸고, Enter로 줄의 필드와 줄 전체, 그 아래 stack trace 줄을 봅니다.

access log는 목록에 시각, status, method, bytes, path를 보입니다. 보관한 줄에서 모두 같은 host, client, 날짜는 숨기고 머리 줄에 `hidden: host int.example.com · client 203.0.113.9`처럼 적습니다. `c`는 원문 줄을 보이고, ←/→는 목록을 가로로 밉니다.

통계 패널은 초당 줄 수, 오류 수, status 범주나 level별 수, 마지막 오류, 상위 예외·path·client·프로그램을 보여 줍니다. 화면이 보관한 줄(기본 10,000줄)만 셉니다. 파일 전체를 세려면 `--stats`를 쓰거나, `edc view -n 500000 boot.log`처럼 보관할 줄을 늘립니다.

`edc view --stats boot.log`는 화면 없이 입력 전체의 통계를 출력합니다. 입력을 한 번 읽고 줄을 보관하지 않으므로 큰 파일도 셉니다. 줄 수, event 수, 처음과 마지막 event의 시각, 오류 수, status 범주나 level별 수, 마지막 오류, 상위 10개 예외·path·client·프로그램을 출력합니다. `.gz`와 `.zst`는 풀어서 읽습니다. 상위 목록마다 서로 다른 값은 65,536개까지만 셉니다. 요청 ID가 든 path처럼 값이 그보다 많으면 많이 나온 절반만 남기고 목록에 `approximate counts`라고 적습니다. 이 목록의 수는 실제보다 적을 수 있습니다. `--stats`는 입력 전체를 세므로 `-n`이나 `-f`와 함께 쓸 수 없습니다.

stack trace에서 예외를 적은 첫 줄이 그 event의 예외가 됩니다(예: `java.lang.IllegalArgumentException: Invalid URI path`). 상위 예외는 패키지를 뺀 클래스 이름과 메시지로 event를 셉니다. 메시지에서 숫자가 든 낱말은 `N`으로 바꾸므로 `block 14124 not found`와 `block 14125 not found`는 한 항목입니다. 첫 예외 뒤의 `Caused by:` 줄은 따로 세지 않습니다. `Exception in thread "main" ...`과 Python, JavaScript의 예외 줄도 셉니다. event의 상세 화면에도 `exception`이 보입니다. 터미널이 120열 이상이면 패널을 오른쪽에 둡니다. 패널 폭은 가장 긴 줄에 맞추고 38열을 넘지 않으므로, 통계가 적은 로그에서는 줄을 보일 자리가 넓어집니다. 그보다 좁으면 목록 아래에 둡니다. `i`로 패널을 숨깁니다.

filter를 걸면 패널은 filter에 맞는 줄만 셉니다. 패널 제목에 `filtered`가 붙고 그 아래 `filter` 행에 filter 전체가 보입니다. 머리 줄에도 상태 바로 뒤에 filter가 보입니다. `events` 행은 `3 / 6`처럼 맞는 줄 수와 보관한 전체 줄 수를 함께 보입니다. status 범주와 level 행에는 패널이 센 줄에서 차지하는 비율이 붙습니다.

Tab을 누르면 패널의 행을 고릅니다. ↑/↓로 옮기고 Enter를 누르면 `path:/api/users`나 `status:5xx`처럼 그 행이 filter에 더해집니다. filter에 같은 필드의 조건이 이미 있으면 새 조건으로 바꿉니다. 패널에 머무르므로 이어서 client를 고를 수 있습니다. Backspace는 목록의 Esc처럼 filter를 마지막으로 바꾸기 전으로 되돌립니다. Esc나 Tab을 누르면 목록으로 돌아갑니다.

목록에서 Esc는 한 단계씩 뒤로 갑니다. 고른 줄이 있으면 먼저 새 줄을 다시 따라가고, 그다음부터는 누를 때마다 filter를 바로 전 filter로 되돌립니다. 예를 들어 `score status:2xx`는 `score`로, 그다음은 모든 줄로 돌아갑니다. `x`는 filter를 한 번에 모두 지웁니다. filter가 걸려 있는 동안 머리 줄에 `x clear`가 보이고, 지운 filter는 Esc로 되돌릴 수 있습니다.

filter는 공백으로 나눈 조건이고, 줄은 모든 조건에 맞아야 합니다.

| 조건 | 고르는 줄 |
| --- | --- |
| `timeout` | 그 글자가 든 줄. 대소문자를 가리지 않습니다. |
| `path:/api/users` | path가 이 값인 줄. 값은 필드 전체와 같아야 합니다. |
| `path:/api/*` | path가 `/api/`로 시작하는 줄. `*`는 아무 글자나 대신합니다. |
| `status:5xx`, `status:404` | status 범주나 status 코드가 맞는 줄 |
| `client:`, `method:`, `rpc:`, `level:`, `program:` | client 주소, HTTP method, JSON-RPC method, level, 프로그램이 맞는 줄 |
| `exception:IllegalArgument*` | 상위 예외에 보이는 이름으로 그 예외가 난 event와 그 stack trace 줄 |
| `-path:/health`, `-healthz` | `-` 뒤의 조건에 맞지 않는 줄 |

공백이 든 구절을 한 덩어리로 찾으려면 `"connection refused"`처럼 따옴표로 감쌉니다. 따옴표가 없으면 단어마다 따로 조건이 됩니다. 필드 값에 공백이 있을 때도 `path:"/api/v3 icx_sendTransaction"`처럼 감쌉니다. `*`, `"`, `\`, 공백을 글자로 쓰려면 `path:/api/a\*b`처럼 앞에 `\`를 붙입니다. 패널에서 더한 조건도 이 escape를 쓰므로 패널에 보인 값만 고릅니다. 모르는 필드 이름은 글자로 찾으므로 `10:00:01`은 시각을 찾습니다. filter를 읽지 못하면 입력 칸이 열린 채로 문제를 보여 줍니다.

logrotate가 파일을 옮기면 옛 파일의 나머지를 읽은 뒤(읽지 못하면 그렇다고 알립니다), 그 자리를 표시하고 새 파일을 처음부터 읽습니다. 파일이 작아지거나, 제자리에서 다시 쓰여 마지막으로 읽은 바이트가 그 자리에 없으면 처음부터 다시 읽습니다.

출력이 터미널이 아니거나 `NO_COLOR`가 설정되어 있으면 `cat`처럼 바이트를 그대로 냅니다. `-n N`은 마지막 N줄을 냅니다. 입력이 pipe이면 한 줄을 64 MB까지만 보관하고, 더 긴 줄은 앞부분만 남기며 잘린 줄 수를 stderr에 알립니다. `-f`는 `tail -F`처럼 파일을 따라가고, `-n` 없이 주면 마지막 10줄부터 시작합니다.

## 파일 읽기

`edc cat <path...>`은 파일의 위치와 내용을 출력하고, 설정 파일과 소스 코드를 색으로 구분합니다.

```bash
# 파일 둘을 각자의 위치 줄 아래에 출력
edc cat .env.local .env.production
# 소스 파일에 줄 번호를 붙여 pager로 보기
edc cat -n -p internal/edc/cat.go
# 디렉터리 바로 아래의 파일
edc cat /etc/nginx/sites-enabled
# 하위 디렉터리와 숨김 파일까지
edc cat -r --hidden config/
# 키와 구조만
edc cat --mask .env
# 다른 명령의 출력
kubectl get cm app -o yaml | edc cat --as yaml
```

파일마다 `==>`, 경로, 형식, 크기를 적은 위치 줄로 시작하고 내용이 이어집니다. 파일 사이에는 빈 줄을 둡니다.

형식은 파일 이름으로 정합니다. 아래 설정 형식은 edc가 직접 읽어 키, 문자열, 숫자, 주석을 색으로 구분합니다.

- `dotenv`: `.env`, `.env.*`, `*.env`
- `json`: `*.json`, `*.jsonl`, `*.ndjson`
- `yaml`: `*.yaml`, `*.yml`
- `toml`: `*.toml`
- `ini`: `*.ini`, `*.cfg`, `*.cnf`, `*.conf`, `*.properties`와 systemd unit인 `*.service`, `*.socket`, `*.timer`, `*.mount`, `*.target`

그 밖의 파일은 [chroma](https://github.com/alecthomas/chroma)의 lexer로 읽습니다. Go, Python, shell script 같은 소스 코드와 `Dockerfile`, `Makefile`, `nginx.conf` 같은 파일을 알며, keyword, 문자열, 숫자, 주석을 구분합니다. diff에서는 더한 줄과 뺀 줄을 구분합니다. 512 KB보다 큰 소스 코드는 색 없이 출력하고 위치 줄에 그 사실을 적습니다.

`--as <format>`은 모든 입력의 형식을 정합니다. 위 설정 형식 이름이나 `go`, `python`, `bash` 같은 언어 이름을 주고, 색을 끄려면 `text`를 줍니다. 모르는 이름은 상태 2로 끝나는 오류입니다.

형식을 모르는 파일은 색 구분 없이 출력합니다. binary 파일은 위치 줄만 적고 내용을 생략합니다. 터미널에서는 내용에 든 escape 문자를 지워서, 파일이 커서를 옮기거나 터미널 설정을 바꾸지 못하게 합니다.

`-n`은 줄 번호를 보여 주며, 번호는 파일마다 1부터 셉니다.

경로를 주지 않고 stdin이 pipe이면 stdin을 읽습니다. 경로에 `-`를 줘도 stdin을 읽습니다. stdin에는 파일 이름이 없으므로 `--as`로 형식을 알려 줍니다.

디렉터리를 주면 바로 아래의 파일을 이름순으로 출력하고, symlink가 가리키는 파일도 읽습니다. `--hidden`은 숨김 파일을 포함합니다. `-r`은 하위 디렉터리까지 읽으며, 이때 `.gitignore`를 적용하고 symlink는 따라가지 않습니다. 이름으로 준 디렉터리는 `.gitignore` 규칙이 제외해도 읽습니다. `--no-ignore`는 `.gitignore` 규칙을 끕니다.

`--mask`는 키와 구조를 남기고 값을 `••••••••`로 바꿉니다. 비밀처럼 보이는 이름만 고르지 않고 모든 값을 가리며, 값과 같은 줄에 있는 뒤쪽 주석도 함께 가립니다. `ini` 파일에서는 들여 쓴 줄, 값이 없는 줄, `\`로 끝난 줄에 이어지는 줄을 줄 전체로 가립니다. 이런 줄은 앞 값이 이어진 부분일 수 있기 때문입니다.

`--mask`는 위 다섯 설정 형식만 읽습니다. 소스 코드, 형식을 모르는 파일, binary 파일은 값을 가릴 수 없으므로 건너뛰고, 이유를 stderr에 알린 뒤 상태 1로 끝납니다.

기본은 `cat`처럼 터미널에 바로 씁니다. `-p`를 주면 터미널에서 출력을 `PAGER`의 명령으로 넘기고, `PAGER`가 없으면 `less`를 씁니다. `LESS`가 없으면 `FRX`로 두므로, 출력이 한 화면에 들어가면 `less`가 바로 끝나고 내용은 화면에 남습니다. `PAGER`가 `cat`이거나 비었을 때, `TERM`이 비었거나 `dumb`일 때, stdin을 키보드로 받을 때는 `-p`를 줘도 pager를 쓰지 않습니다. `PAGER`는 공백으로 나누어 직접 실행하고 shell을 거치지 않습니다. pager를 띄우지 못하면 터미널에 바로 씁니다.

출력이 터미널이 아니면 `cat`처럼 위치 줄과 pager 없이 바이트를 그대로 냅니다. `-n`을 주면 `cat -n`과 같은 모양으로 번호를 붙이고, `--mask`를 주면 값을 가린 줄을 냅니다. 터미널에서 `NO_COLOR`가 설정되어 있으면 위치 줄과 내용을 색 없이 냅니다.

읽지 못한 파일은 원인을 stderr에 알리고, 나머지 파일을 출력한 뒤 상태 1로 끝납니다.

## 파일 확인

`edc file <path...>`은 파일이 무엇인지 알려 줍니다. 형식은 이름이 아니라 내용으로 정하고, 파일 상태와 속성, 형식별 정보도 함께 보여 줍니다. `edc file`은 읽기만 하며 파일을 바꾸거나 옮기거나 지우지 않습니다.

```bash
# 파일 하나: 형식, 앞부분, 상태, 형식별 정보
edc file /usr/bin/ssh
# sha256을 계산해 같은 디렉터리의 checksums.txt와 비교
edc file --hash edc_linux_amd64.tar.gz
# 256 MiB보다 큰 파일도 끝까지 읽기
edc file --full /var/log/syslog
# 파일 여러 개를 한 줄씩
edc file /etc/hosts /etc/resolv.conf
# 디렉터리: 안의 항목을 형식별로 세기
edc file /etc/ssh
# script에서 쓸 JSON
edc file /etc/hosts --json -
```

경로가 하나이면 묶음 하나를 출력합니다. 묶음은 종류, 실제 경로, symbolic link를 따라간 각 단계, 형식으로 시작하고, 이어서 앞의 64바이트를 hex로 보여 줍니다. `-v`를 주면 256바이트를 보여 줍니다. PEM 개인 키가 든 파일은 `BEGIN` 줄 뒤에서 dump를 멈추고, DER 개인 키, PKCS#12 묶음, 암호화된 PKCS#8 키는 한 바이트도 보여 주지 않습니다. `--redact`를 주면 dump를 빼고 출력합니다.

그 아래에는 파일에 해당하는 검사기마다 구역이 이어집니다.

| 구역 | 대상 | 보여 주는 것 |
| --- | --- | --- |
| File status | 모든 경로 | mode, 소유자, 그룹, link 수, 크기, 할당 크기, 시각, mount 위치, 파일 시스템 |
| Attributes | 모든 경로 | xattr 이름, SELinux label, macOS quarantine, flag, ACL |
| Text | 텍스트 | encoding, BOM, 줄 끝, 줄 수, 마지막 줄바꿈, 가장 긴 줄, JSON·YAML·TOML 문법 |
| Log | 시각이 있는 텍스트 | 로그 형식, 처음과 마지막 시각, 시간 순서 |
| Executable | ELF, Mach-O | 형식, 아키텍처, linkage, interpreter, 필요한 라이브러리, Go 버전 |
| Certificate | PEM, DER, SSH 공개 키 | subject, issuer, 유효 기간, SAN, 키 |
| Archive | tar, zip, gzip, zstd, xz, bzip2 | 형식, 항목 수, 압축 전 크기, 큰 항목 |
| SQLite | SQLite 데이터베이스 | page 크기, journal mode, 텍스트 encoding, table |
| Hash | `--hash`를 줄 때 | sha256과 `checksums.txt` 비교 결과 |
| Open by | 경로가 하나일 때 | 파일을 열고 있는 process |
| Package | 경로가 하나일 때 | 파일을 가진 패키지와 패키지 기록과의 비교 결과 |

7z, rar, lz4는 Archive 구역에 형식만 적고 내용은 읽지 않습니다.

경로가 여러 개이면 경로마다 상태, 종류와 형식, 크기, 경로, 가장 중요한 사실을 한 줄로 출력합니다. process와 패키지 조회는 호스트 전체를 뒤지므로 경로가 하나일 때만 합니다. JSON에서는 각 경로의 `next` 필드에 경로 하나로 다시 보는 명령이 있습니다.

디렉터리를 주면 바로 아래의 항목을 형식별로 셉니다. 일반 파일은 앞부분만 읽고, 하위 디렉터리로 내려가지 않으며 symbolic link를 따라가지 않습니다. 항목은 10,000개까지 읽습니다. 이름과 내용이 맞지 않는 파일과 읽지 못한 파일의 수도 셉니다. 안의 파일로 hash를 계산하지 않고, process와 패키지도 조회하지 않습니다.

### 한도

- 형식을 고를 때는 파일 앞의 4096바이트까지만 읽습니다.
- 줄 수, sha256, 패키지 비교, archive 항목처럼 파일 전체가 필요한 값은 256 MiB 이하인 파일에서만 잽니다. 더 큰 파일은 그 값을 `not measured`에 적고 다음 명령으로 `edc file --full <path>`을 보여 줍니다. `--full`을 주면 파일 전체를 읽습니다.
- 문법 검사는 8 MiB 이하인 파일만 합니다. `--full`을 줘도 이 한도는 그대로입니다.
- 압축된 archive는 압축을 푼 데이터가 4 GiB를 넘으면 멈추고, 이때 값은 하한입니다. `--full`을 줘도 이 한도는 그대로입니다.
- `--timeout`은 모든 경로를 합친 제한 시간이며 기본값은 10s입니다. 시간이 다 되도록 답이 없는 경로는 skip이 되고, 그 뒤의 경로는 시작하지 않습니다.

JSON의 `not_measured` 필드는 재지 않은 값을 `<값>: <이유>` 모양으로 적습니다. 예를 들어 286 MiB인 텍스트 파일은 `text: size_limit`을 남깁니다. 나올 수 있는 항목은 아래와 같습니다.

- `text: size_limit`, `text: timeout`
- `syntax: size_limit`
- `sha256: size_limit`, `sha256: timeout`
- `package: size_limit`
- `archive: size_limit`, `archive: timeout`, `archive: stream_limit`

### 경고

경고가 있으면 그 경로의 상태는 warn입니다. 아래 사실은 경고를 냅니다.

- 확장자가 내용과 맞지 않습니다. 예를 들어 텍스트 파일의 이름이 `.gz`로 끝납니다.
- symbolic link가 깨졌거나, 고리를 이루거나, 40단계를 넘게 이어집니다.
- JSON, YAML, TOML 파일에 문법 오류가 있습니다.
- 인증서가 만료됐거나, 30일 안에 만료되거나, 아직 유효하지 않습니다. PEM 블록을 해석하지 못한 경우도 경고입니다.
- sha256이 `checksums.txt`에 적힌 값과 다릅니다.
- 파일이 dpkg나 rpm 기록과 다릅니다. dpkg와 rpm의 설정 파일은 경고하지 않습니다.
- macOS quarantine 속성이 붙어 있습니다.
- 로그 회전 뒤처럼 process가 같은 이름의 지워진 파일을 열고 있습니다.
- SQLite의 `-wal` 파일이 비어 있지 않아 table 목록이 오래됐을 수 있습니다.
- archive가 잘렸거나 읽을 수 없습니다.
- 일부 process를 읽지 못했거나, 제한 시간 때문에 process나 디렉터리 조회가 중간에 멈췄습니다.
- edc가 읽는 동안 파일이 바뀌었습니다.

경로를 읽지 못하면 그 경로는 실패합니다. 없는 경로도 실패하지만, Linux나 macOS에서 경로를 하나만 주면 그 이름의 지워진 파일을 연 process를 찾아보고, 있으면 경고로 바꿉니다. 실패한 경로가 있으면 종료 코드는 1이고, 그 밖에는 0입니다.

### 플랫폼별 참고

- 패키지: Linux에서는 dpkg md5sums나 `rpm -V`로 파일을 비교합니다. dpkg 설정 파일은 dpkg status 파일의 `Conffiles` 항목에 적힌 checksum과 비교합니다. Homebrew `Cellar` 아래의 파일은 formula와 버전을 알려 주지만 내용은 비교하지 않습니다. Homebrew가 파일마다 checksum을 기록하지 않기 때문입니다.
- process: Linux에서는 `/proc`을 읽고 macOS에서는 `lsof`를 실행합니다. 다른 사용자의 process까지 보려면 root로 실행합니다. root가 아니면 Linux는 경고를 내고, macOS는 Open by 구역에 `lsof`가 내 process만 보여 준다고 적습니다.
- Linux에서는 `/proc/<pid>/fdinfo`의 inode로도 파일을 연 process를 찾습니다. 커널이 fdinfo에 inode 줄을 주지 않으면 다른 이름으로 파일을 연 process를 놓칠 수 있고, Open by 구역에 그 사실을 적습니다.

## 로그 검색

`edc grep <pattern> [path...]`는 로그를 검색합니다. 출력은 `grep`과 같습니다. 파일이 여럿이면 경로를, `-n`이면 줄 번호를 붙이고, `-C N`은 앞뒤 줄을 더합니다. 디렉터리는 안의 파일을 모두 찾고, binary 파일은 건너뛰며, `.gz`와 `.zst`는 풀면서 차례로 읽습니다.

```bash
# 디렉터리에서 문자열 검색
edc grep timeout /var/log/app/
# 최근 10분의 5xx 응답
edc grep --since 10m --ordered --status 5xx /var/log/nginx/access.log
# 가장 최근 오류 20건, stack trace 포함
edc grep --level error --last 20 app.log
# 정규식, 대소문자 무시, 앞뒤 2줄
edc grep -E -i -C 2 'order=[0-9]+' app.log
# 다른 명령의 출력
kubectl logs deploy/api | edc grep -i refund
```

`--level`, `--status`, `--since`, `--until`이 있으면 첫 인자가 실제 파일이나 디렉터리일 때 패턴을 생략할 수 있습니다.

`edc grep`은 세 가지 방법으로 `grep`보다 적게 읽습니다.

| 옵션 | 건너뛰는 것 |
| --- | --- |
| `--since`와 `--ordered` | `--since`와 `--until`은 시각으로 줄을 거릅니다. 로그가 시간 순서면 `--ordered`를 줍니다. 그러면 16곳을 찍어 순서를 확인하고, 마지막 시각이 `--since`보다 이른 파일을 건너뛰고(`.gz`와 `.zst`는 수정 시각으로), 시각을 이진 탐색해 `--since` 근처부터 읽습니다. 수 GB 로그의 최근 구간도 수 MB만 읽습니다. `--ordered`가 없으면 파일 전체를 읽습니다. 몇 곳의 표본으로는 표본 사이의 짧은 역행을 알 수 없기 때문입니다. |
| `--last N` | 파일 끝에서 거꾸로 읽어 N건을 찾으면 멈춥니다. |
| index | 64 MB 이상인 파일을 24시간 안에 두 번째로 검색하면 캐시 디렉터리에 index를 만듭니다. 다음 검색부터는 패턴, 시각, level, status가 있을 수 있는 블록만 읽습니다. index의 시각 범위는 정확하므로 `--ordered` 없이도 동작합니다. |

index는 1 MB 블록마다 글자 trigram, 시각 범위, level, status 범주를 기록하며 크기는 파일의 0.8%입니다. 파일의 첫 검색은 `grep`처럼 전체를 읽고 표시만 남깁니다. `--index`는 지금 만들고, `--no-index`는 쓰지 않습니다. 파일이 줄거나 첫 블록이나 마지막으로 index한 블록이 바뀌면 index를 버립니다. 블록이 checksum과 맞지 않으면 index를 버리고 파일 전체를 읽습니다. 블록의 20%보다 많이 맞을 수 있으면 파일을 순서대로 읽습니다.

index는 로그가 뒤에만 쌓인다고 가정합니다. 제자리에서 고친 파일은 크기가 줄거나 첫 블록이나 마지막 index 블록이 바뀌기 전까지 index를 그대로 쓰므로, 그런 파일에는 `--no-index`나 `--verify-index`를 쓰세요. stderr가 터미널이면 검색마다 index를 썼는지, 만들었는지, 왜 쓰지 않았는지 알립니다. `--verify-index`는 index 결과를 전체 읽기와 비교합니다.

`--level warn`은 warn 이상인 줄입니다. stack trace 줄은 그 `ERROR` 줄의 level과 시각을 물려받습니다. `--status`는 `5xx`, `404`, `500-503`을 쉼표로 이어 받습니다. `--since`와 `--until`은 `10m`, `2h`, `1d`, `2026-10-27 09:00`, `09:00`을 받습니다.

종료 코드는 맞는 줄이 있으면 0, 없으면 1, 오류가 나면 2입니다.

## 파일 찾기

`edc find [pattern] [path...]`는 이름으로 파일과 디렉터리를 찾습니다. 파일 내용은 `edc grep`으로 찾습니다.

```bash
# 현재 디렉터리에서 선택 화면 열기
edc find
# 고른 파일을 편집기로 열기
vim "$(edc find)"
# 고른 디렉터리로 이동
cd "$(edc find -t d)"
# 패턴에 맞는 것을 좋은 순서대로 출력
edc find nginxconf /etc
# 최근 10분 안에 바뀐 100 MB 이상인 파일
edc find --changed 10m --size +100M /var
# 다른 명령의 출력 줄에서 고르기
git ls-files | edc find
```

| 실행 | 결과 |
| --- | --- |
| 터미널에서 `edc find` | 선택 화면이 열리고, Enter를 누르면 경로를 stdout에 씁니다. |
| `vim "$(edc find)"` | 선택 화면은 터미널에 그리고, stdout에는 고른 경로만 씁니다. |
| `edc find <pattern> [path...]` | 일치하는 것을 좋은 순서대로 stdout에 씁니다. |
| `edc find .`, `edc find /etc`, `edc find src/` | `.`이나 `..`, 또는 `/`가 들어 있고 디렉터리를 가리키는 인자 하나는 패턴이 아니라 찾을 곳입니다. |
| `<command> \| edc find` | 경로를 주지 않으면 stdin의 줄을 후보로 씁니다. 이때 `--type`, `--size`, `--changed`는 디스크의 경로가 필요하므로 오류가 납니다. |
| 터미널도 패턴도 없음 | 모든 후보를 경로순으로 씁니다. |

### 선택 화면

글자를 치면 목록이 좁혀집니다. 맨 위 줄에는 일치 수와 후보 수가 보입니다. 디렉터리를 읽는 동안 목록이 계속 늘어납니다. 질의가 비어 있으면 최근에 바뀐 파일이 먼저 나옵니다. 줄마다 경로, 파일 크기, 마지막으로 바뀐 뒤 지난 시간을 보입니다. 디렉터리는 `/`, symlink는 `@`로 끝납니다.

| 키 | 동작 |
| --- | --- |
| `Enter` | 고른 경로를 stdout에 쓰고 끝냅니다. |
| `Esc`, `ctrl+c` | 아무것도 쓰지 않고 종료 코드 130으로 끝냅니다. |
| `↑` `↓`, `ctrl+p` `ctrl+n`, `PgUp` `PgDn`, `Home` `End` | 선택을 옮깁니다. |
| `Backspace`, `ctrl+w`, `ctrl+u` | 글자, 단어, 질의 전체를 지웁니다. |
| `←` `→` | 범위를 이름, 내용, 뜻으로 바꿉니다. 질의는 그대로입니다. |
| `ctrl+o` | 고른 것을 `$VISUAL`이나 `$EDITOR`로 엽니다. 둘 다 없으면 `vi`로 엽니다. |
| `ctrl+v` | 고른 파일을 `edc view`로 엽니다. |
| `ctrl+f` | 패턴을 입력받아, 고른 경로의 `edc grep` 결과를 `edc view`로 보여 줍니다. |
| `ctrl+t` | 고른 디렉터리 안, 또는 고른 파일이 든 디렉터리에서 `$SHELL`을 엽니다. `EDC_PATH`에는 고른 것의 절대 경로가 들어 있습니다. `SHELL`이 없으면 `/etc/passwd`의 로그인 셸을, 그것도 없으면 `/bin/sh`를 엽니다. 선택 화면을 닫고 edc가 셸로 바뀌므로, `exit`하면 `edc find`를 실행한 셸로 돌아갑니다. |
| `Tab` | 고른 것의 미리보기를 켜고 끕니다. |

미리보기는 고른 것의 권한, 크기, 바뀐 뒤 지난 시간을 보입니다. 일반 파일은 앞 64 KiB 안의 줄을 보이고, NUL 바이트가 있으면 binary로 표시합니다. 디렉터리는 이름 200개까지, symlink는 대상을 보입니다. FIFO, socket, 장치 파일은 열지 않습니다. 읽기가 막히거나 장치 상태가 바뀔 수 있기 때문입니다. 터미널이 120칸 이상이면 오른쪽, 그보다 좁으면 목록 아래에 둡니다.

질의 아래의 범위 줄에 세 범위가 보입니다. 이름 범위는 `edc find`가 읽은 경로를 거릅니다. 내용 범위는 `edc grep --code`와 같은 엔진으로 파일 내용에서 질의를 찾습니다. 소문자만 친 질의는 대소문자를 가리지 않습니다. 뜻 범위는 `edc search --meaning`과 같은 엔진으로 코드를 뜻으로 순위화합니다. 선택 화면은 semantic 모델을 내려받지 않습니다. 모델이 없으면 뜻 범위는 키워드 순위로 찾고, 상태 줄에 그 사실을 보입니다. 내용과 뜻 범위는 입력이 멈춘 뒤에 찾고, 질의가 두 글자 이상이어야 합니다. 줄마다 경로, 줄 번호, 그 줄의 내용을 보입니다. 미리보기는 맞은 줄 둘레를 보입니다. 제외 규칙을 끄면(`ctrl+r`) 내용 범위는 숨김 파일도 찾습니다. `edc find`는 어느 범위에서나 경로만 씁니다. stdin으로 후보를 받으면 찾을 파일이 없으므로 이름 범위만 보입니다.

편집기나 `edc view`를 끝내면 선택 화면으로 돌아옵니다. stdout이 터미널이 아니면 `ctrl+o`, `ctrl+v`, `ctrl+f`, `ctrl+t`는 동작하지 않습니다. 출력이 `edc find`를 부른 명령으로 가기 때문입니다.

### 일치와 순서

패턴의 글자가 경로에 같은 순서로 있으면 일치합니다. 그래서 `adjrn`으로 `audit_journal.go`를 찾습니다. 공백으로 나눈 단어는 모두 맞아야 합니다. 파일 이름 안, 단어의 시작, 이어진 글자에서 맞으면 점수가 높습니다. `_`, `-`, `.`, `/`를 건너뛴 것은 이어진 것으로 보므로 `sshdconfig`로 찾으면 `sshd_config`가 먼저 나옵니다. 점수가 같으면 짧은 경로가 먼저입니다. 패턴에 대문자가 없으면 대소문자를 가리지 않습니다.

파일 이름 전체가 같은 것만 찾으려면 단어 앞에 `=`를 붙입니다. `=nginx.conf`는 `/etc/nginx/nginx.conf`를 찾고, `nginx.conf.bak`이나 `conf.d/nginx.conf.default`는 찾지 않습니다. `etc =nginx.conf`처럼 다른 단어와 섞어 쓸 수 있고, 대소문자 규칙은 같습니다. `--group`으로 찾을 때는 원격 호스트의 edc도 이 문법을 알아야 합니다. 이전 버전은 `=`를 일반 글자로 찾고 파일 이름 전체와 비교하지 않으므로, 그 호스트에서 `edc update`를 실행하세요.

`-E`를 주면 패턴을 경로에 대한 정규식으로 보고, 결과는 경로순으로 씁니다.

### 읽는 범위

- 숨김 파일을 포함하고 `.git`은 건너뜁니다.
- `.gitignore`는 git 작업 트리 안에서 시작할 때만 적용합니다. `/srv`에서 시작하면 배포한 checkout의 `.gitignore`를 적용하지 않으므로 무시 대상인 로그도 결과에 남습니다. `--no-ignore`로 규칙을 끕니다.
- 시작 경로의 파일 시스템에 머물고 다른 마운트에는 들어가지 않습니다. `--cross-mounts`를 주면 들어갑니다. `/proc`, `/sys`, `/dev` 같은 커널 파일 시스템은 항상 건너뜁니다.
- `/var/lib/docker/overlay2`, `/var/lib/docker/image`, `/var/lib/containerd/io.containerd.snapshotter.v1.*`, `/var/lib/containers/storage/overlay*` 아래의 컨테이너 이미지 층은 건너뜁니다. 이미지마다 `/etc`와 `/usr`의 사본이 있기 때문입니다. `--layers`를 주면 포함합니다. `/var/lib/docker/containers` 아래의 컨테이너 로그는 결과에 남습니다.
- symlink는 따라가지 않습니다.
- 다른 일이 남지 않았는데 5초 동안 응답하지 않는 디렉터리가 있으면, 그 디렉터리를 stderr에 알리고 찾은 결과로 끝냅니다. `--timeout`(기본 60초)은 검색 전체의 시간 제한입니다.
- stderr가 터미널이면 건너뛴 마운트, 커널 파일 시스템, 이미지 층을 요약 줄로 알립니다. `-v`는 경로를 하나씩 보입니다.

`--type`은 `f`, `d`, `l`을 받습니다. `--size +100M`은 100 MiB 이상인 일반 파일, `--size -1K`는 1 KiB 미만인 파일만 남깁니다. `--changed 10m`은 최근 10분 안에 바뀐 것만 남깁니다. 크기와 시각은 `--size`, `--changed`, 선택 화면에서만 읽습니다. `-0`은 경로를 NUL로 끝내므로 `xargs -0`과 함께 씁니다. `--json <path>`는 일치한 경로, 건너뛴 디렉터리, 읽지 못한 디렉터리를 씁니다.

### 여러 호스트에서 찾기

`edc find --group <group> <pattern> <path...>`는 `edc remote` 그룹의 호스트마다 `edc find`를 실행합니다. 인벤토리와 OpenSSH 설정은 `edc remote`와 같습니다. 원격 호스트의 `.`은 SSH 사용자의 홈이므로 찾을 경로를 반드시 줘야 합니다.

```bash
edc find --group web nginx.conf /etc
```

stdout에는 일치마다 `host:path` 한 줄을 쓰므로 파이프로 넘길 수 있습니다. 찾지 못한 호스트와 그 이유는 stderr에 씁니다. 원격 `edc`가 `edc find`보다 오래되었으면 `오래된 edc`로 표시하므로, 그 호스트에서 `edc update`를 실행하세요. `edc`가 없는 호스트에서 `find(1)`로 대신하지 않습니다. 일치 방식과 기본값이 다르기 때문입니다. `--json <path>`는 호스트별 결과를 씁니다.

### 속도

Ubuntu 25.10, CPU 12개, 캐시가 채워진 상태에서 잰 값입니다(2026-11-12).

| 검색 | `edc find` | `find` |
| --- | --- | --- |
| `/usr`, 항목 254,334개 | worker 4개 0.21–0.24초, 12개 0.12초 | 0.47–0.50초(`-name`) |
| `/`, 한 파일 시스템, `--layers` | 1.26–1.31초, 항목 807,298개 | 1.76–2.0초(`-xdev`), 807,834개 |
| `/`, 한 파일 시스템, 기본값 | 0.60–0.62초, 항목 387,419개 | — |

`--layers`를 줘도 `find`가 536개 더 많습니다. `edc find`가 건너뛰는 `.git` 아래 항목 535개와, `find`가 출력하는 시작 경로 `/`입니다. 기본값의 목록은 `find / -xdev`에서 이미지 층과 `.git`을 뺀 목록과 같았습니다. 경로 80만 개에 질의 하나를 계산하는 데 11–16ms가 걸립니다. 운영 호스트에서 CPU를 덜 쓰도록 worker는 기본 4개이고, `--workers`로 바꿉니다.

종료 코드는 일치하거나 고르면 0, 일치하는 것이 없으면 1, 오류가 나면 2, 선택 화면을 취소하면 130입니다.
