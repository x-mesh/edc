[English](host.md) | **한국어** · [README로 돌아가기](../README.ko.md)

# 호스트 상태와 점검

[호스트 정보](#호스트-정보) · [호스트 점검 (Linux와 macOS)](#호스트-점검-linux와-macos) · [서비스 보기 (Linux)](#서비스-보기-linux) · [Container 보기 (Linux와 macOS)](#container-보기-linux와-macos) · [최근 호스트 변경 (Linux)](#최근-호스트-변경-linux) · [커널과 systemd 이벤트 (Linux)](#커널과-systemd-이벤트-linux) · [현재 범위](#현재-범위) · [Listening port](#listening-port)

## 호스트 정보

`edc info`는 기본으로 public IP를 조회합니다. `ns1.google.com`에 `o-o.myaddr.l.google.com` DNS 질의 하나를 IPv4로 보냅니다. `-v`를 주면 ipinfo.io에도 물어 기관, 도시, 지역, 국가, 시간대를 함께 보여 줍니다. 3초 안에 응답이 없으면 조회를 멈추고 그 줄을 빼고 출력합니다. 조회를 끄려면 `--public=false`를, 제한 시간을 바꾸려면 `--timeout`을, 실패 원인을 보려면 `-v`를 씁니다. 외부 DNS 서버로 가는 질의를 막는 네트워크에서는 기본 출력에 public IP가 나오지 않습니다.

일부 섹션만 보려면 섹션 이름을 인자로 줍니다. 이름은 `system`, `network`, `disk`, `memory`, `process`, `listen`, `limits`입니다. 예를 들어 `edc info network`는 네트워크 섹션만, `edc info network disk`는 두 섹션을 보여 줍니다. 섹션을 고른 것은 그 부분을 자세히 보려는 것이므로 `-v`의 상세 내용을 기본으로 보여 주고, 짧게 보려면 `-v=false`를 줍니다. 네트워크 섹션의 상세 내용에는 ipinfo.io 조회가 들어 있으므로, 조회하지 않으려면 `--public=false`를 줍니다. 섹션을 고르면 banner 없이 전체 출력과 같은 순서로 출력합니다. 고른 섹션에 필요한 정보만 모으므로 `edc info network`는 디스크와 프로세스를 읽지 않습니다. `system` 섹션에는 진단 지원 여부도 함께 나옵니다. `-v`의 system 섹션은 부팅 시각과 시간대도 보여 줍니다. Linux에서는 CPU 구성(소켓, 코어, 스레드, NUMA 노드, VT-x나 AMD-V), cpufreq governor와 driver, BIOS 버전과 날짜, 켜진 보안 모듈(SELinux나 AppArmor), 커널 taint 표시도 보여 줍니다. machine check, oops, warning, soft lockup처럼 커널이 문제를 겪었다는 표시는 경고색입니다. 배포판이 따로 쓰는 bit는 edc가 뜻을 모르므로 번호로 적습니다. macOS에서 `limits`는 `Unsupported`로 나옵니다. 모르는 이름을 주면 종료 코드 2로 끝납니다.

`edc info`는 메모리 상태, 프로세스 요약, 진단 기능의 지원 여부도 표시합니다. Linux의 사용량은 `MemTotal - MemAvailable`이며, 제공되는 캐시·buffer·회수 가능한 slab 값을 함께 보여 줍니다. macOS의 회수 가능량은 Mach의 free·inactive page를 기준으로 추정하며, 파일 기반 메모리와 압축된 물리 메모리를 구분합니다. 세부 카운터는 서로 겹칠 수 있으므로 합산하지 않습니다. 이 값만으로 메모리 압박을 판정하지 않습니다.

프로세스 요약에는 관측한 프로세스 수, thread 수와 그 수집 범위, RSS가 높은 상위 3개를 표시합니다. 프로세스별 공유 page가 중복될 수 있으므로 RSS를 합산해 host 메모리 사용량으로 해석하지 않습니다.

`edc info`는 다음 신호도 기본으로 표시합니다. 모두 파일, syscall, sysctl에서 읽으며 외부 명령은 실행하지 않습니다.

- `Platform`: DMI의 제조사와 제품 이름입니다(예: `Amazon EC2 m5.large`). Oracle Cloud에서는 chassis asset tag로 `Oracle Cloud`를 덧붙입니다. Linux에서는 CPU가 hypervisor를 알리거나 DMI가 QEMU나 가상 머신을 가리키면 `virtual machine`을, container runtime의 표식이 있으면 그 이름을 덧붙입니다. macOS에서는 모델 식별자를 표시합니다.
- `Clock`(Linux): `adjtimex`가 알려 주는 커널의 시간 동기화 상태입니다. 오차는 표시하지 않습니다. 커널의 오차 값은 갱신 사이에 늘어나기만 하는 상한이라 실제 오차가 아닙니다.
- `DNS`: `/etc/resolv.conf`의 nameserver와 search domain입니다. 파일이 systemd-resolved stub을 가리키면 실제 upstream 서버를 보여 줍니다.
- `Pressure`와 `OOM kills since boot`(Linux): CPU, 메모리, I/O의 PSI some avg10과 `/proc/vmstat`의 `oom_kill` counter입니다.
- 마운트가 읽기 전용이거나 inode 사용률이 80% 이상이면 디스크 줄 끝에 `(read-only)`나 `(inodes N%)`를 붙입니다. macOS의 서명된 system volume은 원래 읽기 전용이므로 표시하지 않습니다.
- Linux에서는 지워진 파일을 process가 아직 열고 있으면 디스크 줄 끝에 `(deleted-open 12.0 GB in 3 files, java)`도 붙입니다. 이 공간은 `du`에는 보이지 않지만 `df`에는 잡히고, 마지막 process가 파일을 닫아야 풀립니다. edc는 `/proc/<pid>/fd`를 읽어 inode마다 한 번만 세고, 가장 큰 파일을 잡은 process 이름을 적습니다. `-v`는 가장 큰 파일 5개를 PID, process, 경로와 함께 보여 줍니다. root가 아니면 다른 사용자의 파일을 읽지 못해 값이 하한이고 `≥`를 붙입니다. file descriptor 200000개에서 멈춥니다.

Local IP 줄마다 인터페이스의 링크 속도를 `10 Gb/s`처럼 붙입니다. Linux에서 NIC와 bond는 자기 속도를 보여 줍니다. bridge와 VLAN은 uplink의 속도를 알려 주지 않으므로 `lower_*` 링크를 따라 bond나 NIC까지 내려가 `2 Gb/s via bond0`처럼 적습니다. VM 탭, veth, vxlan에는 속도를 붙이지 않습니다. macOS에서는 `SIOCGIFMEDIA` ioctl로 Ethernet 포트의 속도를 읽고, Wi-Fi에는 붙이지 않습니다.

`-v`는 시스템 전체의 열린 파일 수, IPv6 기본 경로(Linux), 인터페이스별 MTU·MAC·링크 속도와 duplex·IPv6 주소, 마운트 옵션을 더합니다. 인터페이스는 IPv4 주소나 링크 로컬이 아닌 IPv6 주소를 가진 것만 보여 줍니다. Linux에서는 링크가 올라와 있고 bond, bridge, VLAN에 속하지 않은 NIC도 주소가 없으면 줄 끝에 `no address`를 붙여 보여 줍니다. Linux의 `-v`는 bond마다 모드와 속도를 쓰고, 그 아래에 slave별 속도를 씁니다. active-backup 모드에서는 slave마다 `active`나 `backup`을 붙이고, MII 상태가 `up`이 아닌 slave에는 그 상태를 붙입니다.

`-v`는 마운트마다 Device 줄에 파일시스템 종류(macOS·Linux)와 inode 사용률을 붙입니다. 사용률 뒤에는 `inodes 2.1% (21/1000)`처럼 사용 개수와 전체 개수를 씁니다. Linux에서는 마운트 목록 뒤에 Physical Disks 블록이 나옵니다. 디스크마다 크기, `SSD`나 `HDD`, 모델을 쓰고, 파티션·LVM·multipath를 거쳐 그 디스크 위에 놓인 마운트를 씁니다. `SSD`와 `HDD`는 커널의 rotational 값으로 정합니다. RAID 컨트롤러가 만든 가상 디스크는 컨트롤러가 이 값을 정하므로 실제 매체와 다를 수 있습니다. 광학 드라이브는 나오지 않습니다. root로 실행하면 NVMe 디스크에는 SMART/Health 로그에서 읽은 건강 줄이 붙습니다. 수명 사용률, 남은 예비 블록, 온도, 누적 쓰기, 전원이 켜진 시간, 미디어 오류이며 `nvme smart-log`와 같은 값입니다. root로 실행하면 그 뒤에 RAID Controllers 블록이 나옵니다. MegaRAID 컨트롤러마다 배터리, 가상 디스크의 상태와 캐시 정책, 디스크를 씁니다. SAS 디스크에는 SMART 상태, 온도, 전원이 켜진 시간, 정정하지 못한 오류, grown defect도 붙습니다. SATA 디스크에는 SMART 상태, 온도, 전원이 켜진 시간, 쓰기 수명 사용률, 재할당·대기·복구 불가 섹터가 붙습니다.

Linux의 `-v`는 `/proc/meminfo`와 커널 설정에서 읽은 메모리 줄을 더합니다. 익명 메모리와 공유 메모리, 회수할 수 없는 slab, 페이지 테이블, 커널 스택, dirty와 writeback 페이지, commit 한도 대비 commit된 메모리와 overcommit 모드, transparent huge page와 고정 huge page, swappiness, NUMA 노드가 둘 이상일 때 노드별 사용량, 0이 아닐 때 하드웨어 오류로 격리된 메모리입니다. commit 한도는 overcommit 모드가 `strict`일 때만 할당을 막습니다.

프로세스 상세에서 `-v`는 RSS 상위 10개, 시작 뒤 누적 CPU 시간 상위 5개, 스레드 수 상위 5개를 보여 줍니다. Linux에서는 스레드마다 상태를 세고, 중단할 수 없는 대기(D) 상태의 스레드와 좀비 프로세스를 부모와 함께 보여 줍니다. 프로세스의 상태는 main thread 하나의 상태이므로 스레드 단위로 셉니다. I/O 스레드 하나만 D인 프로세스는 프로세스 단위로는 D로 보이지 않습니다.

`Listening Ports`는 연결을 기다리는 TCP·UDP 소켓의 수를 표시합니다. loopback 주소에 바인드한 소켓은 개수에만 포함하고, 나머지는 포트·주소·프로세스를 최대 5줄까지 나열합니다. 주소나 PID만 다른 소켓은 `edc listen`처럼 한 줄로 묶습니다. 묶은 주소가 가장 긴 주소 하나보다 넓으면 `100.83.200.248 +1`처럼 첫 주소와 나머지 주소 수를 보여 줍니다. `-v`는 TCP·UDP 소켓을 모두 나열하고, 목록 앞에 요약을 보여 줍니다. Linux에서는 TCP 연결을 상태별로 세고, established 연결을 가장 많이 받은 대기 포트를 보여 줍니다. 이 값은 `/proc/net/tcp`와 `/proc/net/tcp6`에서 읽으며, local port가 대기 포트인 established 연결을 그 포트가 받은 연결로 셉니다. 대기 소켓이 많은 프로세스도 보여 주고, accept 큐에 연결이 쌓인 TCP listener가 있으면 쌓인 수와 한도를 보여 줍니다. 전체 표는 `edc listen`으로 봅니다. macOS에서 root가 아니면 다른 계정의 소켓은 목록에 나오지 않습니다.

기본 출력은 관련 값을 한 행에 묶습니다. `-v`를 주면 긴 커널 정보, 메모리 계산 기준, 공유 page 주의사항, Python 버전도 표시합니다. Python 버전 확인은 pyenv 같은 shim을 거치면 수백 ms가 걸리므로 기본 출력에서는 하지 않습니다.

진단 지원 여부는 현재 프로세스의 I/O 접근, PSI, eBPF 상세 조건을 확인합니다. 다른 PID의 접근 권한은 다를 수 있습니다. Linux의 eBPF 확인은 kernel BTF와 effective capability만 읽으며 program을 불러오거나 attach하지 않습니다. `prerequisites met`는 실제 attach 성공을 보장하지 않습니다. 미지원·권한 부족·확인 실패는 이유와 함께 표시합니다.

메모리나 프로세스 수집에 실패하면 오류를 표시하고 종료 코드 `1`을 반환합니다.

Linux에서는 `edc info`의 `Network Limits`에 conntrack 사용량과 한도, `tcp_mem` 상한 대비 TCP memory page와 orphan socket 수, 임시 port 범위와 예약 port, accept/SYN 대기열 한도, socket buffer 상한, 패킷 처리 backlog/budget, neighbor 한도, forwarding과 `rp_filter`를 요약합니다. `-v`는 TCP buffer 설정과 개별 sysctl 이름, 읽지 못한 이유도 표시합니다. `-v`는 TCP socket 수와 0이 아닌 drop·오류 카운터도 보여 줍니다. 이 카운터는 부팅 뒤 늘어나기만 하므로 한 번 읽어서는 언제 늘었는지 알 수 없고, 지금도 늘고 있는지는 두 번 읽는 `edc check`로 봅니다. Linux에서 `-v`는 `Kernel Limits`도 보여 줍니다. task 수와 `kernel.pid_max`·`kernel.threads-max`, 사용자별 inotify 한도, `vm.max_map_count`입니다. thread도 PID를 하나씩 쓰므로 `/proc/loadavg`의 task 수를 `pid_max`와 비교합니다. 값이 없거나 권한이 부족하면 `unavailable`로 표시하며, macOS에서는 이 항목을 `unsupported`로 표시합니다. 설정값만으로 연결 실패를 판정하지 않습니다.

## 상태 점검 (Linux와 macOS)

`edc check`는 Linux나 macOS 호스트에서 지금 고장 난 곳을 찾습니다. service, process, load average, 메모리, 디스크, 커널 로그, 시간, 네트워크, container, 파일 핸들, 재부팅 필요 여부, 미적용 보안 업데이트를 읽습니다. 기본 점검은 아무것도 바꾸지 않고 외부로 보내지 않습니다. 예외는 `endpoint` 하나이며, 설정 파일에 `require_endpoints`를 적었을 때만 돕니다. [루틴](#점검-루틴)은 설정 파일에 적은 셸 명령도 실행합니다. 문제마다 이어서 볼 edc 명령을 알려 줍니다.

```bash
edc check
edc check --json -                  # 점검마다 결과 하나
edc check --group daily             # edc remote 그룹의 호스트마다 edc check 실행
```

| 점검 | fail | warn |
|---|---|---|
| `service` | unit이 실패했거나 `require_units`의 unit이 inactive이거나 없음 | unit의 상태가 바뀌는 중이거나 `auto-restart`에 머묾 |
| `process` | | defunct process가 있거나, 1초 동안 계속 D 상태인 process가 있음 (250ms 간격으로 다섯 번 읽음) |
| `load` | 1분과 5분 load average가 모두 core 수의 2배 이상 | 같은 값이 core 수의 1배 이상 |
| `memory` | 가용 메모리가 5% 미만 | 가용 메모리가 10% 미만 |
| `disk` | mount의 사용률이나 inode 사용률이 95% 이상 | 같은 값이 90% 이상이거나 mount가 읽기 전용 |
| `cert` | 인증서 파일이 만료됨 | 인증서 파일이 30일 안에 만료됨 |
| `storage` | SMART가 디스크 실패를 알리거나, NVMe의 남은 예비 블록이 기준보다 적거나, 보증 쓰기 수명을 100% 이상 썼거나, md RAID가 degraded 또는 inactive이거나, MegaRAID 디스크가 failed, offline, unconfigured bad이거나, MegaRAID 가상 디스크가 optimal이 아니거나, SAS 디스크가 고장을 예측하거나, SATA 디스크에서 pre-fail SMART 속성이 임계값 이하로 내려감. MegaRAID 컨트롤러 뒤의 SAS·SATA 디스크와 RAID 컨트롤러 없이 붙은 디스크를 같은 기준으로 판정합니다. 경고 칸의 uncorrected error만 다릅니다 | 보증 쓰기 수명을 90% 이상 썼거나, NVMe에 미디어 오류가 있거나, ATA 디스크에 재할당·대기·복구 불가 섹터가 있거나, md 배열이 recovery, resync, reshape 중이거나, MegaRAID 디스크가 재구성 중이거나 고장 예측·미디어 오류가 있거나, SAS 디스크가 다른 정보 예외(IE)를 알리거나 grown defect가 있거나 한계 온도에 이르렀거나, RAID 컨트롤러 없이 붙은 SAS 디스크에 읽기·쓰기·검증 uncorrected error가 있거나(MegaRAID 컨트롤러 뒤에서는 컨트롤러의 미디어 오류 수가 같은 사건을 셉니다), MegaRAID 배터리를 교체해야 하거나, 가상 디스크의 캐시가 write-back에서 write-through로 내려감 |
| `kernel` | 최근 1시간에 OOM kill, 디스크 I/O 오류, 읽기 전용 전환, lockup, oops가 있음 | 최근 1시간에 segfault나 커널 WARNING이 있음, 최근 7일에 hung task가 있음, 커널 ring buffer(`/dev/kmsg`)에 하드웨어 오류가 있음 |
| `time` | | 시계가 동기화되지 않음 |
| `network` | default route가 없거나, route interface가 내려갔거나 carrier가 없거나, conntrack·TCP 메모리·`tcp_max_orphans` 사용률이 90% 이상 | `/etc/resolv.conf`나 nameserver가 없거나, 같은 사용률이 80% 이상이거나, gateway의 neighbor 항목이 `FAILED`나 `INCOMPLETE`이거나, drop 카운터가 1초 사이에 늘어났거나, bond slave가 내려갔거나 같은 bond의 다른 slave보다 느리거나(Linux), 물리 NIC가 낼 수 있는 속도보다 낮게 붙었거나 부팅 뒤 링크가 10번 이상 끊겼거나 수신 오류가 1초 사이에 늘어났거나(Linux), Tailscale이 로그인을 요구하거나, 업데이트·`--accept-routes` 알림 밖의 문제(health)를 알리거나, exit node가 offline이거나, node key가 7일 안에 만료됨 |
| `endpoint` | `require_endpoints`의 주소가 TCP 연결을 거부했거나, 5초 안에 응답하지 않았거나, 이름을 찾지 못함 | TCP 연결에 1초 넘게 걸림 |
| `container` | restart policy가 있는 container가 0이 아닌 코드나 메모리 부족으로 멈춤, 또는 `always`나 `unless-stopped` container가 코드 0으로 멈춤 | restart policy가 없는 container가 최근 24시간 안에 오류로 멈췄거나, container가 재시작·일시 정지 중이거나 unhealthy |
| `filehandles` | `fs.file-max`의 90% 이상을 사용 | `fs.file-max`의 80% 이상을 사용 |
| `reboot` | | 패키지가 재부팅을 요구하거나 `/boot`에 실행 중인 커널보다 새 커널이 있음 |
| `updates` | | Ubuntu에 설치하지 않은 보안 업데이트가 1개 이상 있음 |
| `bmc` | BMC 임계값 센서(온도, 팬, 전압)가 critical(`cr`)이나 non-recoverable(`nr`) 단계임 | BMC 임계값 센서가 non-critical(`nc`) 단계임 |

`load`는 1분과 5분 load average 중 낮은 값으로 판정합니다. 그래서 짧은 빌드에는 warn이 나오지 않고, 일이 끝나면 곧 warn이 사라집니다. Linux의 load average에는 디스크 I/O를 기다리는 task도 들어갑니다. Linux의 core 수는 호스트에서 online인 core 전체이며, `taskset`이나 `CPUAffinity`로 edc가 쓸 core를 줄여도 같습니다. `next`는 process를 보여 주는 `edc top`입니다.

fail이 하나라도 있으면 종료 코드가 1입니다. NIC drop처럼 부팅 뒤 늘어나기만 하는 카운터는 한 번 읽어서는 언제 늘었는지 알 수 없습니다. 그래서 Linux의 `network`는 drop 카운터를 1초 간격으로 두 번 읽고, 늘어난 카운터가 있으면 warn입니다. 보는 카운터는 listen 대기열의 overflow와 drop, softnet drop, NIC의 missed·FIFO 오류, conntrack drop과 insert 실패, UDP 수신 buffer 오류, TCP 메모리 pressure와 abort입니다. 두 번째로 읽기 전에 `--timeout`이 끝나면 카운터는 판정하지 않고 요약에 그렇게 적습니다. tun, WireGuard, Tailscale 같은 가상 interface는 link 상태를 `unknown`으로 알리므로 판정하지 않습니다. gateway는 neighbor table만 읽고 패킷을 보내지 않습니다. table에 gateway 항목이 없으면 아직 gateway로 보낸 적이 없는 것이라 경고하지 않습니다. Linux에서는 backup slave까지 bond slave마다 `mii_status`와 속도를 읽습니다. active-backup 모드에서 bond의 속도는 활성 slave의 속도뿐이므로, 느린 slave로 failover하면 bond가 그 속도로 떨어집니다. 802.3ad 모드에서는 커널이 속도가 다른 포트를 묶지 않습니다. `mii_status`를 읽지 못한 slave는 판정하지 않습니다. bond slave의 link failure 수는 부팅 뒤 늘어나기만 하므로 판정하지 않습니다. Linux에서는 링크가 올라온 물리 NIC도 읽고, 쓰지 않아 내려간 포트는 판정하지 않습니다. NIC와 상대 장비가 광고한 link mode는 root 없이 `ETHTOOL_GSET` ioctl로 읽습니다. 양쪽이 모두 광고한 최고 속도보다 낮게 붙었으면 케이블 불량으로 속도를 낮춘 것입니다. 1 Gb/s 이상을 지원하는 NIC가 100 Mb/s 이하로 붙었으면 상대가 광고한 최고 속도를 경고에 적습니다. 상대 광고를 알리지 않는 드라이버도 있고, 그때는 10 Gb/s NIC가 1 Gb/s로 붙어도 의도한 연결일 수 있어 판정하지 않습니다. 커널은 부팅 뒤 링크가 오르내릴 때마다 `carrier_changes`를 셉니다. 끊긴 횟수가 10번 이상이면 warn이고, 기간 없이는 횟수를 판단할 수 없으므로 부팅 뒤 지난 시간을 함께 적습니다. CRC·frame 오류는 1초 사이에 늘었을 때만 경고하고, 부팅 뒤 합계는 같은 NIC에 다른 경고가 있을 때 옆에 붙입니다. NIC 경고가 이미 적은 bond slave는 bond 경고에 다시 적지 않습니다. `tailscaled`가 실행 중이면 로컬 socket에 상태를 묻고, tailnet으로는 패킷을 보내지 않습니다. `tailscale down`은 의도한 상태일 수 있어 `Stopped`는 판정하지 않습니다. socket이 1초 안에 답하지 않으면 요약에 적고 판정하지 않습니다. Mac App Store판 Tailscale은 읽지 않습니다.

Linux의 `kernel`은 hung task와 하드웨어 오류를 찾으려고 `/dev/kmsg`를 한 번 더 읽습니다. ring buffer는 현재 부팅의 기록을 담습니다. 버퍼가 가득 차면 커널이 가장 오래된 기록부터 지우므로, 요약에 남은 가장 오래된 기록의 날짜를 적습니다. 하드웨어 오류 기록은 고친 뒤에도 재부팅 전까지 남으므로 fail이 아니라 warn입니다. `/dev/kmsg`를 읽지 못하면 이 신호들은 최근 1시간만 확인하고 경고를 남깁니다. 커널은 `/dev/kmsg` 기록에 부팅 뒤 지난 시간을 적는데, 오래 켜 둔 호스트에서는 이 시계가 벽시계와 벌어질 수 있습니다. 513일 동안 켜져 있던 호스트에서는 journal보다 약 하루 이른 시각으로 나왔습니다. 그래서 이런 호스트에서는 7일 경계와 근거의 날짜가 대략적인 값입니다.

macOS에서는 다음 원천을 읽습니다.

| 점검 | macOS 원천 | Linux와 다른 점 |
|---|---|---|
| `service` | `launchctl list` | 실행 중이 아니고 양수 종료 코드로 끝난 job을 실패로 봅니다. 쉬고 있는 agent의 `-9`처럼 signal로 끝난 job은 실패가 아닙니다. 사용자로 실행하면 자기 세션의 agent를, `sudo`로 실행하면 system daemon을 봅니다. `next`는 `launchctl list <label>`입니다. |
| `process` | `ps` | defunct process만 셉니다. macOS에는 Linux와 같은 뜻의 D 상태가 없습니다. |
| `memory` | `kern.memorystatus_vm_pressure_level` | pressure 단계로 판정합니다. `warn`이면 warn, `critical`이면 fail입니다. macOS는 원래 가용 메모리가 적게 보입니다. |
| `disk` | `df`와 `statfs` | 읽기 전용 mount는 판정하지 않습니다. 서명된 system volume이나, mount한 설치 파일처럼 원래 가득 찬 disk image이기 때문입니다. |
| `storage` | `diskutil list physical`, `diskutil info` | 물리 디스크마다 SMART 상태와 NVMe 값을 읽습니다. root와 `smartctl`이 필요 없습니다. macOS에는 md RAID가 없습니다. |
| `network` | `route -n get default`, `ifconfig <interface>`, neighbor table, `/etc/resolv.conf`, Tailscale socket이나 `/Library/Tailscale`의 port 파일 | conntrack, TCP 메모리, orphan socket, drop 카운터는 보지 않습니다. `utun`처럼 `status` 줄이 없는 interface는 link 상태를 `unknown`으로 봅니다. |
| `kernel` | `/Library/Logs/DiagnosticReports`, `~/Library/Logs/DiagnosticReports` | 최근 1시간에 쓰인 보고서를 셉니다. kernel panic과 `JetsamEvent`(메모리가 모자라 커널이 process를 끝냄)는 fail, 앱 crash와 hang 보고서는 warn입니다. CPU·wakeup 보고서는 세지 않습니다. |
| `load` | `vm.loadavg` | 기준이 같습니다. |
| `container`, `filehandles` | Docker socket, `kern.num_files`와 `kern.maxfiles` | Linux와 같습니다. |
| `thermal` | `notifyutil -g com.apple.system.thermalpressurelevel` | macOS에만 있습니다. `heavy`는 warn, `trapping`과 `sleeping`은 fail입니다. `moderate`는 부하가 걸리면 흔히 나오는 단계라 경고하지 않습니다. |
| `backup` | `tmutil destinationinfo`, `tmutil latestbackup` | macOS에만 있습니다. 마지막 Time Machine 백업이 7일보다 오래되면 warn입니다. 백업 대상이 없으면 `skip`입니다. |

Linux의 `storage`는 `/proc/mdstat`, NVMe SMART/Health 로그, `smartctl --json`을 읽습니다. NVMe 로그는 edc가 NVMe 관리 명령 ioctl로 직접 읽으므로 NVMe 디스크에는 `smartctl`이 필요 없습니다. RAID 컨트롤러 없이 붙은 SATA·SAS 디스크도 edc가 직접 읽고, `smartctl`은 그 밖의 디스크에만 씁니다. `smartctl`이 없고 edc가 직접 읽은 디스크도 없으면 SMART 쪽은 `skip`입니다. 다른 디스크도 있으면 edc가 읽은 디스크는 판정하고 나머지 디스크에 대한 경고 줄을 남깁니다. `smartmontools`를 설치하면 나머지 디스크도 확인할 수 있습니다. NVMe ioctl, `SG_IO`, `smartctl`은 root가 필요합니다. root가 아니면 md 배열만 판정하고 경고 줄을 남깁니다. MegaRAID 컨트롤러 뒤의 디스크는 `/dev/bus/0 [megaraid,1]`처럼 `-d` 종류를 함께 보여 줍니다.

Dell PERC 같은 MegaRAID 컨트롤러는 `smartctl` 없이도 edc가 직접 읽습니다. `megaraid_sas` 관리 장치에 읽기 전용 명령 다섯 가지를 보냅니다. 디스크 목록, 디스크 정보, 가상 디스크 목록, 가상 디스크 속성, 배터리 상태입니다. 커널은 이 장치의 장치 파일을 만들지 않으므로, edc가 `/dev` 아래 임시 디렉터리에 장치 파일을 만들어 연 뒤 바로 지웁니다. root가 필요합니다. 배터리 판정은 OpenBSD `mfi` 드라이버를 따릅니다. BBU는 배터리가 없거나, 교체가 필요하거나, 용량이 부족하면 경고합니다. iBBU는 전압이 낮거나, 방전 중이거나, learn cycle을 요청했거나 진행 중일 때도 경고합니다. 그래서 iBBU는 정기 learn cycle이 도는 동안에도 경고가 납니다. 기본 캐시 정책이 write-back인데 지금 write-through로 쓰는 가상 디스크도 경고합니다. 컨트롤러는 배터리를 믿지 못할 때 캐시를 이렇게 내립니다. 컨트롤러를 읽었으면 그 컨트롤러의 가상 디스크에는 `smartctl`이 필요 없습니다.

컨트롤러 뒤의 SAS 디스크에는 `smartctl -d megaraid,N`처럼 컨트롤러를 거쳐 SCSI 명령도 보냅니다. 보내는 명령은 LOG SENSE와 READ DEFECT DATA뿐이고, 둘 다 디스크 상태를 읽기만 하고 바꾸지 않습니다. 먼저 디스크가 지원하는 log page 목록을 받고, 그 목록에 있는 page만 요청합니다. SATA 디스크와 failed, offline, unconfigured bad 디스크에는 보내지 않습니다. informational exceptions page가 고장 예측(ASC 0x5D)을 알리면 실패이고, 그 밖의 코드는 경고입니다. grown defect는 ATA 디스크의 재할당 섹터처럼 경고하고, 디스크의 한계 온도 이상이어도 경고합니다. log page의 정정하지 못한 오류는 컨트롤러가 센 미디어 오류와 같은 사건이라 경고를 따로 만들지 않습니다. 대신 미디어 오류 줄에 grown defect 수와 가동 시간을 덧붙입니다. `smartctl`도 같은 디스크를 읽어 SMART 실패로 판정했으면 그 디스크의 코드는 다시 적지 않습니다.

컨트롤러 뒤의 SATA 디스크에는 `smartctl -d megaraid,N`이 SATA 디스크에 하듯 ATA SMART 명령을 ATA PASS-THROUGH(16)에 실어 보냅니다. 보내는 명령은 SMART READ DATA, SMART READ THRESHOLDS, 그리고 log 목록과 Device Statistics log를 읽는 SMART READ LOG뿐입니다. ATA PASS-THROUGH는 어떤 ATA 명령이든 실을 수 있으므로, edc는 이 세 명령으로만 CDB를 만듭니다. pre-fail 속성이 임계값 이하로 내려가면 실패입니다. ATA는 이것을 고장이 가깝다는 신호로 정합니다. old-age 속성은 임계값 아래로 내려가도 실패로 보지 않습니다. 재할당·대기·복구 불가 섹터(속성 5, 197, 198)가 있으면 경고합니다. 쓰기 수명 사용률은 Device Statistics log에서 읽습니다. 수명 속성은 제조사마다 번호가 다르기 때문입니다. 기준은 NVMe의 쓰기 수명과 같습니다. SATA 디스크의 SMART 상태 값(SMART RETURN STATUS)은 읽지 않습니다. 디스크가 이 값을 레지스터로 돌려주는데 컨트롤러가 레지스터를 전해 주지 않기 때문입니다. `smartctl`도 같은 디스크를 읽어 SMART 실패나 섹터를 보고했으면 edc는 다시 적지 않습니다. `smartctl`은 ATA 디스크의 쓰기 수명을 읽지 않으므로, 수명은 그대로 edc가 판정합니다.

RAID 컨트롤러 없이 붙은 SATA·SAS 디스크도 edc가 SMART를 직접 읽습니다. 블록 장치에 `SG_IO` ioctl로 MegaRAID 뒤 디스크와 같은 읽기 전용 명령을 보냅니다. 명령은 다음 조건을 모두 맞춘 디스크에만 보냅니다: SCSI 장치 종류가 0이고, 떼어 낼 수 없고, USB에 붙지 않았고, MegaRAID 뒤에 있지 않아야 합니다. vendor가 `ATA`이면 SATA 디스크로, SAS end device에 붙어 있으면 SAS 디스크로 봅니다. 다른 RAID 컨트롤러의 가상 디스크 같은 그 밖의 장치에는 명령을 보내지 않습니다. 가상 머신 가운데에는 `QEMU HARDDISK`처럼 vendor를 `ATA`로 보여 주는 가상 디스크가 있습니다. QEMU는 SMART 값을 지어내 돌려주므로 이런 디스크도 읽지 않습니다. 판정 기준은 MegaRAID 뒤 디스크와 같습니다. 다만 SAS 디스크에는 컨트롤러가 센 미디어 오류 수가 없으므로 log page의 정정하지 못한 오류로 경고합니다. `smartctl`도 같은 디스크를 읽었으면 `smartctl`의 판정을 그대로 두고 디스크를 한 번만 셉니다. 이때 SATA 디스크의 쓰기 수명만 edc 값으로 채웁니다. `smartctl`이 이 값을 읽지 않기 때문입니다. 대기 상태(standby)인 디스크는 SMART 명령을 받으면 깨어날 수 있습니다. `-n standby` 없이 실행한 `smartctl`과 같습니다.

macOS에서 `time`, `reboot`, `updates`는 `skip`입니다. Linux 결과에는 `thermal`과 `backup`이 없습니다. `bmc`는 `ipmitool sdr list full`을 한 번 실행하며 root가 필요합니다. IPMI 장치(`/dev/ipmi0`, `/dev/ipmi/0`, `/dev/ipmidev/0`)가 있는 Linux 호스트에서만 결과에 나옵니다. 임계값 센서의 상태만 판정합니다. 배터리나 전원 공급 장치 같은 이산형 센서는 상태가 `ok`나 `ns`뿐이고, `ns`는 빈 슬롯에도 나오므로 판정하지 않습니다.

`reboot`는 `/var/run/reboot-required`, `/var/run/reboot-required.pkgs`, `/boot`의 커널을 읽습니다. 요약에는 재부팅이 필요한 이유가 나옵니다. `/boot`에 실행 중인 것보다 새 커널이 있으면 커널 업데이트가 재부팅해야 적용된다는 뜻입니다. 커널이 아닌 패키지도 재부팅을 요청할 수 있고, 그 업데이트도 재부팅해야 적용될 수 있습니다. 근거에는 재부팅을 요청한 시각과 지난 일수, 설치된 커널과 실행 중인 커널의 부팅 시각, 요청한 패키지가 나옵니다. `-v`가 없으면 근거의 묶음마다 앞의 5줄과 나머지 줄 수만 보이고, `-v`와 `--json`은 모두 보여 줍니다.

`updates`는 Ubuntu의 `/usr/lib/update-notifier/apt-check`를 `LC_ALL=C`로 실행하고, 표준 오류에 나오는 업데이트 수를 읽습니다. 수는 마지막 `apt update`로 받은 로컬 apt 캐시 기준입니다. 서버에 접속하지 않고 CVE 목록과 대조하지도 않습니다. 요약에는 보안 업데이트 수와 전체 업데이트 수가 나오고, 근거에는 마지막으로 `apt update`가 성공한 시각과 지난 일수가 나옵니다. 그 시각은 `/var/lib/apt/periodic/update-success-stamp`의 수정 시각이며, 파일이 없으면 근거를 적지 않습니다. `apt-check`는 1초쯤 걸리므로 `edc check`도 1초쯤 길어질 수 있습니다. Ubuntu가 아닌 Linux처럼 `apt-check`가 없으면 `skip`입니다. `apt-check`가 실패하거나 10초 안에 끝나지 않거나 출력 형식이 다르면 이유와 함께 `skip`입니다.

`service`가 실패한 unit을 찾으면 계속 떠 있어야 하는 unit을 요약의 앞에 적습니다. `systemd-run`이 `--unit` 없이 만든 `run-r…`나 `run-p…-i….service` 같은 unit은 그 뒤에 오고, `next`는 목록의 첫 unit을 엽니다.

`--group`은 `edc remote`의 inventory와 OpenSSH 설정을 씁니다. 각 호스트에 `check`가 있는 edc가 있어야 합니다. 표에는 호스트마다 한 줄이 나옵니다. 결과를 받지 못한 호스트는 SSH 실패나 `check`가 없는 edc처럼 그 이유를 보여 줍니다.

이미 확인한 결과를 받아들이려면 `config.toml`에 `[check]` 표를 넣으세요.

```toml
[check]
accept = ["reboot"]
accept_units = ["systemd-networkd-wait-online.service"]
accept_containers = ["job-*"]
accept_mounts = ["/media/*"]
require_units = ["nginx.service"]
cert_paths = ["/etc/myapp/tls/*.crt"]

[check.limits]
disk = [90, 95]
memory_available = [10, 5]
usage = [80, 90]
```

`endpoint`는 점검 중 유일하게 패킷을 보냅니다. `[check]`나 루틴의 `require_endpoints`에 `host:port`를 하나라도 적었을 때만 결과에 나옵니다. edc는 주소마다 TCP 연결을 하나씩 동시에 열어 최대 5초 기다린 뒤 닫고, 데이터는 보내지 않습니다. fail 줄에는 주소와 원인이 적히고, `next`에는 처음 실패한 주소를 보는 `edc tcp check` 명령이 옵니다.

`accept`에는 위 표의 점검 이름을 씁니다. 받아들인 점검은 `skip`으로 나오고 요약 앞에 `받아들임 (warn)` 같은 표시가 붙습니다. JSON의 `metrics.accepted_status`에는 원래 상태가 남습니다.

`accept_units`, `accept_containers`, `accept_mounts`에는 glob 패턴을 씁니다. 패턴에 맞는 이름은 판정하지 않습니다. 대신 요약 끝에 받아들인 개수가 붙고, `metrics.accepted`에 이름이 남습니다.

`cert`는 파일마다 첫 인증서를 읽습니다. 읽는 위치는 `/etc/letsencrypt/live/*/cert.pem`, `/etc/kubernetes/pki`의 Kubernetes와 etcd 파일, `/var/lib/kubelet/pki`의 kubelet 파일, nginx와 Apache 설정에서 `ssl_certificate`와 `SSLCertificateFile`이 가리키는 절대 경로입니다. `cert_paths`로 절대 경로 glob을 더할 수 있습니다. key 파일처럼 인증서가 없는 파일은 건너뜁니다. `/etc/ssl/certs`의 CA 묶음은 만료된 루트가 늘 섞여 있어 읽지 않습니다. root가 아니면 root가 필요한 파일을 경고 줄에 적고, 하나도 읽지 못하면 `skip`입니다.

`[check.limits]`의 값은 모두 `[warn, fail]` 백분율입니다. `usage`는 conntrack, TCP 메모리, 파일 핸들에 적용됩니다. `memory_available`은 남은 비율이므로 warn 값이 fail 값보다 크거나 같아야 합니다.

`--group`으로 실행하면 각 호스트가 자기 설정 파일을 읽습니다. `[check]` 표는 결과가 나온 호스트에 넣으세요.

### 점검 루틴

루틴은 `config.toml`에 이름을 붙여 둔 규칙 묶음입니다. `edc check <루틴>`으로 실행하고, 그룹의 호스트마다 실행하려면 `edc check --group <이름> --routine <루틴>`을 씁니다.

```toml
[check.routines.web]
checks = ["service", "disk", "kernel", "network", "endpoint"]
require_units = ["nginx.service", "app-api.service"]
require_endpoints = ["db.internal:5432", "cache.internal:6379"]

[[check.routines.web.commands]]
name = "app-health"
run = "curl -fsS http://localhost:8080/health"
timeout = "5s"
level = "fail"
```

`checks`에 적은 점검만 결과에 나옵니다. 비워 두면 모든 점검이 나옵니다. accept 목록, `require_units`, `require_endpoints`, `cert_paths`는 `[check]`의 값에 더해집니다. `checks`가 비어 있지 않은데 `endpoint`가 없으면 그 루틴은 endpoint에 접속하지 않습니다. 루틴의 `limits` 표에 적은 값은 `[check.limits]`의 같은 값을 대신합니다.

명령은 `sh -c`로 실행하고, 결과 이름은 `check.cmd.<name>`입니다. 종료 코드가 0이면 `pass`이고, 다른 코드면 `fail`입니다. `level = "warn"`이면 `warn`이 됩니다. `timeout`(기본 10s) 안에 끝나지 않으면 `fail`이고, edc가 명령과 그 자식 process를 멈춥니다. 결과에는 출력의 마지막 10줄이 4 KiB까지 남습니다. 명령의 결과를 받아들이려면 `accept`에 `cmd.<name>`을 넣으세요.

다른 사용자가 설정 파일을 바꿀 수 없을 때만 명령을 실행합니다. 읽은 설정 파일과 그 상위 디렉터리를 모두 검사해서, 그중 하나라도 그룹이나 다른 사용자가 쓸 수 있거나 주인이 다른 사용자이면 명령마다 `skip`으로 나옵니다. `/tmp`처럼 sticky bit가 있는 디렉터리는 다른 사용자가 쓸 수 있어도 괜찮습니다. `sudo edc check`는 root의 설정 파일을 읽으므로, 이 규칙이 다른 사용자가 root 권한으로 명령을 실행하는 것을 막습니다.

루틴과 명령의 이름에는 `a-z`, `0-9`, `_`, `-`만 씁니다.

### Webhook 알림

`edc check --notify`와 `edc jobs --notify`는 결과를 `config.toml`에 적은 webhook으로 보냅니다. cron이나 systemd timer로 실행하면 호스트에 문제가 생겼을 때 메시지를 받을 수 있습니다.

```toml
[[notify.webhooks]]
name = "ops"
url = "https://hooks.slack.com/services/T000/B000/XXXX"
format = "slack"   # json(기본), slack, discord
on = "warn"        # fail(기본), warn, always
```

```bash
edc check --notify
edc jobs --notify
```

`format = "slack"`은 `{"text": ...}`를 보내고 Slack, Mattermost, Rocket.Chat이 받습니다. `format = "discord"`는 `{"content": ...}`를 보냅니다. `format = "json"`은 호스트, 명령, 판정 수, `pass`가 아닌 결과를 보냅니다. 메시지 첫 줄에는 호스트, 명령, 판정 수가 오고, 그 아래에 `fail`과 `warn` 결과를 `next` 명령과 함께 10개까지 적습니다. webhook은 결과가 `on` 기준에 닿을 때만 보냅니다.

webhook이 2xx로 답하지 않으면 edc는 이유를 stderr에 적고, 점검이 통과했어도 종료 코드를 1로 만듭니다. Slack과 Discord URL은 경로가 비밀이므로 오류에는 URL의 scheme과 host만 적습니다. `config.toml`이나 그 위의 디렉터리를 다른 사용자가 바꿀 수 있으면 보내지 않습니다. 루틴의 셸 명령과 같은 규칙입니다. `--notify`는 `--group`과 함께 쓸 수 없습니다. 실행할 때마다 보내며, 지난 결과를 기억하지 않습니다.

<a id="호스트-점검-linux"></a>

## 호스트 점검 (Linux와 macOS)

`edc audit`는 Linux와 macOS 호스트의 노출 상태와 설정을 읽습니다. Linux에서는 파일, sysctl 값, listen 소켓, 로그인 기록, `/proc`, docker socket, containerd task 디렉터리만 읽습니다. macOS에서 읽는 원천은 아래 macOS 단락에 있습니다. 아무것도 바꾸지 않으며 외부로 보내지 않습니다. 읽는 파일이 page cache에 있으면 1초 안에 끝납니다. journal이 큰 호스트의 첫 실행은 몇 초 걸릴 수 있습니다.

```bash
sudo edc audit
sudo edc audit -v               # pass 결과의 근거도 추가
sudo edc audit --json -         # 점검마다 결과 하나
```

`warn`과 `fail` 결과는 요약 아래에 근거를 보여 줍니다. 점검이 찾은 로그인, process, 파일 같은 것입니다. `-v`를 주면 `pass` 결과의 근거도 보입니다. 근거에서 들여 쓰지 않은 줄은 찾은 항목이고, 들여 쓴 줄은 그 항목에서 읽은 값이며, `→`로 시작하는 줄은 edc의 설명입니다. 색을 쓰면 찾은 항목은 굵게, 설명은 회색으로 나옵니다.

| 점검 | fail | warn |
|---|---|---|
| `net.exposed` | DB·제어 포트가 loopback 밖에 열려 있고 호스트 방화벽이 들어오는 트래픽을 허용함 | 같은 포트가 열려 있지만 방화벽이 기본으로 차단하거나, 방화벽을 읽지 못함 |
| `net.firewall` | | input chain에 규칙이 없음 |
| `net.ipv6_open` | | 공인 IPv6 주소가 있고, IPv6 input이 기본 허용이며, IPv6에서 듣는 포트가 있음 |
| `net.ip_forward` | | forwarding이 켜져 있는데 컨테이너 런타임이 없음 |
| `net.reverse_tunnel` | | sshd의 연결 process가 포트를 들음(`ssh -R`), 또는 이 호스트의 ssh client가 `-R`, `-w`, `RemoteForward`, `Tunnel`로 터널을 엶 |
| `ssh.root_login` | | `PermitRootLogin yes` |
| `ssh.password_auth` | 비밀번호 로그인이 켜져 있고 `PermitEmptyPasswords yes` | 비밀번호 로그인이 켜져 있음 |
| `ssh.forwarding` | | `GatewayPorts`가 `yes`나 `clientspecified`이거나 `PermitTunnel`이 켜짐 |
| `ssh.key_files` | 다른 사용자가 `~/.ssh`나 `AuthorizedKeysFile`의 파일에 쓸 수 있음 | |
| `ssh.key_changed` | | `AuthorizedKeysFile` 파일의 mtime이나 ctime이 최근 7일 안임 |
| `ssh.extra_sshd` | | `ssh.service`나 `sshd.service` 밖에서 sshd listener가 실행 중, 또는 systemd가 없는 호스트에서 sshd listener가 둘 이상 |
| `user.uid0` | root 외에 UID 0인 계정이 있음 | |
| `user.empty_pass` | 빈 비밀번호 계정이 있음 | |
| `user.sudo_nopass` | | 비밀번호 없이 모든 명령을 허용하는 sudo 규칙이 있음 |
| `user.sudo_escape` | | `NOPASSWD` sudo 규칙이 `vim`, `find`처럼 shell을 띄울 수 있는 명령을 허용함 |
| `user.root_groups` | | `docker`나 `lxd` 그룹에 멤버가 있음 |
| `login.mismatch` | `lastlog`에 남은 로그인이 `wtmp`에 없거나, `wtmp`와 sshd journal에 `lastlog`보다 늦은 로그인이 있음 | `wtmp`의 원격 터미널 로그인에 sshd journal의 `Accepted`가 없거나, `wtmp`에 0으로 채운 레코드가 있거나, `wtmp`는 비어 있는데 `lastlog`에 로그인이 있음 |
| `login.local_source` | | sshd journal의 `Accepted` 로그인 가운데 출발지가 loopback 주소이거나 이 호스트의 주소인 것이 있음 |
| `history.tampered` | bash나 zsh의 history 파일이 `/dev/null`을 가리키거나 문자 장치이거나, 1분 넘는 세션이 끝난 뒤에 비어 있거나 없음 | 1분 넘는 마지막 세션 동안 history 파일이 바뀌지 않음 |
| `history.disabled` | | 시작 파일이 history를 끔: `unset HISTFILE`, `HISTFILE=/dev/null`, `HISTSIZE=0`, `HISTFILESIZE=0`, `SAVEHIST=0`, `set +o history` |
| `proc.unusual_exe` | | process가 `/tmp`, `/var/tmp`, `/dev/shm`, 메모리(`memfd`)에서 실행 중이거나, 패키지 디렉터리 밖에서 지워진 파일이나 공유 라이브러리를 씀 |
| `proc.preload` | | `/etc/ld.so.preload`에 항목이 있거나 `LD_PRELOAD`로 실행 중인 process가 있음 |
| `proc.socket_shell` | | process의 표준 입력이나 출력이 TCP 연결임(reverse shell) |
| `proc.raw_socket` | | 실행 파일이 임시 디렉터리, 지워진 파일, 메모리에 있거나 어느 dpkg 패키지에도 없는 process가 packet·raw 소켓을 쥠 |
| `proc.remote_share` | | 밖의 중계 서버로 터미널을 공유하는 도구(`tmate`, `sshx`, `upterm`, `tty-share`)가 실행 중이거나, systemd system 서비스 밖에서 터널 도구(`ngrok`, `cloudflared`, `frpc`, `chisel`, `bore`)가 실행 중임 |
| `persist.changed` | | cron, systemd, launchd, 시작 스크립트, `sudoers.d`, `pam.d`, `ld.so.conf.d`, udev, motd 파일이나 계정의 shell 시작 파일, `~/.ssh/rc`가 최근 7일 안에 바뀜 |
| `file.sensitive` | 다른 사용자가 `/etc/shadow`를 읽거나 `/etc/passwd`, `/etc/sudoers`, `docker.sock`에 쓸 수 있음 | |
| `file.path_writable` | 다른 사용자가 root `PATH`의 디렉터리에 쓸 수 있거나 `PATH`에 상대 경로가 있음 | |
| `file.root_exec` | root cron 작업이나 root systemd service가 실행하는 파일, 또는 그 파일까지 가는 경로의 디렉터리에 다른 사용자가 쓸 수 있거나, 그 소유자가 root가 아님 | 그 파일이나 경로의 디렉터리에 group이 쓸 수 있음 |
| `file.pkg_modified` | binary나 PAM 모듈의 MD5가 소속 패키지의 dpkg checksum과 다름 | 그 패키지의 binary나 PAM 모듈이 없음 |
| `file.suid` | | PATH 디렉터리에 어느 dpkg·rpm 패키지에도 속하지 않은 setuid·setgid·file capability 파일이 있음 |
| `kernel.sysctl` | | 하드닝 값이 권장 값과 다름 |
| `kernel.taint` | | `/proc/sys/kernel/tainted`에 강제 적재(F), 커널 트리 밖(O), 서명 없음(E) 모듈이 표시됨 |
| `kernel.lsm` | | AppArmor와 SELinux 가운데 강제 적용 중인 것이 없음: LSM 목록에 없거나, 꺼져 있거나, AppArmor에 enforce 모드인 프로필이 없거나, SELinux가 permissive 모드이거나, 상태를 읽지 못함 |
| `docker.escape` | | 실행 중인 docker 컨테이너가 privileged이거나, 호스트 PID namespace를 쓰거나, `SYS_ADMIN` 같은 capability를 더하거나, `docker.sock`, `containerd.sock`, 호스트 `/`를 쓰기 가능하게 mount함 |
| `containerd.escape` | | containerd나 Kubernetes로 실행 중인 컨테이너에 `docker.escape`가 찾는 설정이 있음 |
| `ctr.privileged` | edc가 모든 capability를 가져 컨테이너가 privileged임 | |
| `ctr.docker_sock` | 컨테이너 안의 `/var/run/docker.sock`이나 `/run/docker.sock`이 socket임 | |
| `ctr.root_user` | | edc가 컨테이너 안에서 UID 0으로 실행됨 |
| `ctr.host_ns` | 컨테이너가 호스트의 PID namespace를 씀 | |
| `mac.sip` | | System Integrity Protection이 꺼져 있거나 사용자 지정 설정임 |
| `mac.gatekeeper` | | Gatekeeper가 꺼져 있음 |

DB·파일 공유·원격 데스크톱·제어 포트는 111, 139, 445, 2049, 2181, 2375, 2376, 2379, 3306, 3389, 4369, 5432, 5672, 5900, 5984, 6379, 8086, 8500, 9042, 9092, 9200, 10250, 11211, 15672, 27017입니다. 호스트 방화벽이 들어오는 트래픽을 막을 때는, docker가 모든 주소에 publish한 그 밖의 포트도 `net.exposed`의 warn이 됩니다. 이 포트는 FORWARD chain을 지나므로 INPUT 차단이 적용되지 않습니다. 이 포트는 `docker-proxy`와 docker socket에서 읽으므로, docker daemon을 `userland-proxy=false`로 실행해도 찾습니다.

`ctr.*` 점검은 컨테이너 안에서만 실행됩니다. 컨테이너인지는 `edc info`와 같은 표식(`KUBERNETES_SERVICE_HOST`, `/.dockerenv`, `/run/.containerenv`)으로 판단하고, 호스트에서는 보고서에 나오지 않습니다. 컨테이너가 호스트의 PID namespace를 쓰면 `ctr.host_ns`는 network namespace도 PID 1의 것과 비교합니다.

`mac.*` 점검은 macOS에서만 실행되고, Linux에서는 보고서에 나오지 않습니다.

`kernel.sysctl`은 다음 값을 권장 값과 비교합니다: `kernel.randomize_va_space`(2), `kernel.kptr_restrict`(1 이상), `kernel.dmesg_restrict`(1), `kernel.yama.ptrace_scope`(1 이상), `kernel.unprivileged_bpf_disabled`(1 이상), `fs.suid_dumpable`(0이나 2), `fs.protected_symlinks`(1), `fs.protected_hardlinks`(1), `fs.protected_fifos`(1 이상), `fs.protected_regular`(1 이상), `net.ipv4.conf.all.accept_redirects`(0), `net.ipv4.conf.all.accept_source_route`(0), `net.ipv4.tcp_syncookies`(1 이상), `kernel.perf_event_paranoid`(2 이상). `/proc/sys`에 없는 값은 결과에 나오지 않습니다. `kernel.kexec_load_disabled`, `kernel.unprivileged_userns_clone`, `net.ipv4.conf.all.rp_filter`, `kernel.sysrq`는 보지 않습니다. 이 값은 배포판 기본값이 권장 값과 다릅니다. 규칙에 넣으면 기본 설정의 호스트도 warn이 되므로 넣지 않았습니다.

로그인과 history 점검은 침입자가 고칠 수 있는 기록끼리 비교합니다. `fail`은 두 기록이 어긋난다는 뜻이며 침입의 증거는 아닙니다. `wtmp`가 시작하기 전의 로그인은 비교할 수 없으므로 결과마다 `wtmp`의 시작 시각을 적습니다.

`login.mismatch`는 `/var/log/wtmp`, 압축되지 않은 `/var/log/wtmp.1`, `/var/log/lastlog`를 읽습니다. `lastlog`에 남은 계정별 마지막 로그인을 `wtmp`의 로그인과 비교하며, 사용자와 터미널이 같고 시각이 1초 안에 맞아야 합니다. `wtmp` 파일마다 마지막 64 MiB만 읽습니다. `wtmpdb`나 `lastlog2`의 SQLite 기록은 읽지 않으며, 그 기록만 있으면 `login.mismatch`는 `skip`입니다.

root로 실행하면 최근 7일의 `systemd-logind`, `sshd`, `sshd-session` journal도 읽고, sshd process의 PID로 세 원천을 짝짓습니다. sshd는 터미널이 있는 세션만 `wtmp`에 남기므로 `scp`, `sftp`, `ssh host 명령`은 journal에만 보입니다. `-v`로 실행하면 `login.mismatch`가 이 접속을 사용자, 출발지, 방식별로 보여 줍니다. 이 접속은 판정을 바꾸지 않습니다.

journal로 `wtmp`와 `lastlog`를 반대 방향으로도 비교합니다. sshd는 터미널 로그인마다 `lastlog`를 고치므로, `wtmp`와 journal에 더 늦은 로그인이 있으면 `lastlog`를 되돌린 것입니다. `wtmp`의 원격 터미널 로그인에 `Accepted`가 없으면 warn입니다. journald는 rate limit에 걸리면 항목을 버리므로 fail로 보지 않습니다. OpenSSH 9.8부터는 `wtmp`, `Accepted`, logind에 같은 PID가 남습니다. 연결 하나가 `ControlMaster`처럼 터미널을 여러 번 열 수 있으므로, `wtmp` 로그인은 PID, 사용자, 주소가 같은 `Accepted`의 연결이 끝나기 전에 시작했으면 그 `Accepted`와 짝짓습니다. `wtmp`에 주소 대신 호스트 이름이 남으면(`UseDNS yes`) 주소는 비교하지 않습니다. 연결은 같은 PID의 `session closed` 기록이나 그 PID의 다음 `Accepted`에서 끝납니다. 그 뒤의 로그인은 재사용된 PID라 짝짓지 않습니다. 7일보다 먼저 시작한 연결은 그 PID의 다른 journal 기록과 `session closed` 기록의 사용자로 확인합니다. 9.8 미만은 `wtmp`에 shell의 PID를 남깁니다. PID가 맞지 않는 로그인은 사용자와 출발지가 같고 2초 안에 남은 `Accepted`로 짝짓고, 그렇게 짝지은 로그인 수를 경고로 알립니다. 후보가 둘 이상이면 journal에서 세션의 끝을 가져오지 않습니다. 하나도 짝짓지 못하면 두 원천을 짝짓지 않습니다. 9.8 미만에서 연결 하나에 터미널을 더 열면(`ControlMaster`) 새 `Accepted`가 남지 않습니다. 그런 로그인이 아직 열려 있으면 shell의 부모를 따라 그 연결의 sshd process를 찾아 그 `Accepted`와 짝짓습니다. 이미 끝난 로그인은 shell의 PID가 다시 쓰였을 수 있어 부모를 따라가지 않습니다. PID로 짝지은 로그인이 하나도 없으면, 그 로그인이 시작할 때 열려 있던 같은 사용자·출발지의 연결과 짝짓고 그 수를 경고로 알립니다. journal에 `Accepted`가 하나도 없으면 journal의 첫 기록 뒤의 로그인을 비교합니다.

`login.local_source`는 `login.mismatch`와 같은 범위의 `sshd`, `sshd-session` journal에서 `Accepted` 기록을 읽습니다. root가 필요하지만 `wtmp`는 필요하지 않습니다. journal을 읽지 못하면 `pass`가 아니라 `skip`입니다.

출발지가 loopback 주소이거나 이 호스트 인터페이스의 주소인 로그인이 범위 안에 하나라도 있으면 warn입니다. 터널, 중계 도구, 로컬 `ssh` 명령이 모두 이런 로그인을 만듭니다. sshd에는 이 호스트의 process가 클라이언트로 보이기 때문입니다.

연결이 아직 열려 있으면 근거에 그 연결이 먼저 나옵니다. 그 줄에는 연결의 반대편 소켓을 쥔 상대 process의 PID, 이름, 실행 파일, 명령 인자가 3개까지 붙습니다. 명령 인자의 비밀 값은 가립니다. 상대 process를 찾지 못한 연결은 찾지 못했다고 표시합니다. `ssh -L`, `-D`, `-J`로 들어온 로그인은 터널을 나르는 `sshd-session`이 상대 process입니다. 이때는 그 터널을 연 ssh 로그인의 사용자, 출발지 주소와 포트, 방식, 시각도 적습니다. 그 로그인이 journal 범위보다 먼저면 출발지 주소와 포트만 적습니다. `Accepted`를 남긴 sshd process가 서버 쪽 소켓을 아직 쥐고 있을 때만 열린 연결로 봅니다. 나머지는 끝난 로그인이며 사용자, 출발지, 방식별로 묶어 횟수와 마지막 시각을 적습니다. 근거는 10줄까지 적습니다. 이미 아는 터널은 `accept`에 `login.local_source`를 넣어 받아들일 수 있습니다.

한계는 다음과 같습니다. 이 호스트의 주소는 실행 시점의 인터페이스 주소입니다. 최근 7일 사이에 주소가 바뀌었으면 예전 주소로 온 로그인을 놓칠 수 있습니다. 중계가 다른 호스트에서 끝나면 sshd에는 그 호스트의 주소가 보입니다. 컨테이너의 주소는 이 호스트의 주소로 보지 않습니다. sshd를 거치지 않은 접근과 지워진 journal은 보이지 않습니다. 출발지가 주소가 아니라 이름이면 판정하지 않고 건수를 경고로 알립니다. 인터페이스 주소를 읽지 못하면 loopback만 비교하고, TCP 표를 읽지 못하면 상대 process를 찾지 않으며, 두 경우 모두 경고로 알립니다. 상대 process 찾기는 OpenSSH 10.0의 동작에 기대므로, 다른 버전에서는 열린 연결이 끝난 로그인으로 보일 수 있습니다.

`history.tampered`는 UID 0이나 1000 이상이고 bash나 zsh를 쓰는 계정을 봅니다. history 파일을 `wtmp`의 `pts/*` 세션과 비교합니다. shell은 끝날 때 history를 쓰므로 세션이 시작된 뒤에 파일이 바뀌어야 합니다. `wtmp`에 로그아웃 기록을 남기지 않는 시스템에서는 세션의 끝을 `systemd-logind` journal에서 찾습니다. 두 원천 모두 세션의 끝이 없으면 `/dev/null` 연결만 확인하고, 시각을 비교하지 못한 계정 수를 경고로 알립니다. 시작 파일이 `HISTFILE`을 다른 경로로 바꾼 계정과 `HISTFILE`이 없는 zsh 계정은 판정하지 않고 계정마다 경고로 알립니다. 시작 파일에 `HISTSIZE=0`, `HISTFILESIZE=0`, `SAVEHIST=0`, `set +o history`가 있는 계정도 history가 비는 것이 정상이라 판정하지 않습니다. 없는 파일을 가리키는 symlink와 디렉터리는 history 파일이 없는 것으로 봅니다. 시작 파일에서는 history 설정만 읽고 shell을 실행하지 않습니다. 나중에 읽는 시작 파일이 설정을 다시 바꾸면 그 값을 따릅니다. `history.disabled`의 근거에는 파일, 줄 번호, 찾은 설정만 나오고 줄 전체는 나오지 않습니다.

SSH 키 점검은 `AuthorizedKeysFile`의 파일을 읽습니다. 기본값은 `.ssh/authorized_keys .ssh/authorized_keys2`입니다. `AuthorizedKeysCommand`가 키를 주면 edc가 확인할 수 없으므로 경고로 알립니다. `ssh.key_changed`는 파일마다 mtime과 ctime 가운데 늦은 쪽을 봅니다. `touch`는 mtime을 되돌릴 수 있지만 ctime은 되돌리지 못합니다. 관리자도 로그인한 뒤 키를 넣으므로 warn만 냅니다. 근거에는 바뀌기 바로 전의 `wtmp` 로그인이 나옵니다.

백도어 점검은 `/proc`를 한 번 훑습니다. `net.reverse_tunnel`은 포트를 듣는 sshd 연결 process를 찾습니다. `ssh -R` client가 연 포트이며, 이 포트로 들어온 연결은 그 ssh 연결을 타고 나갑니다. `ssh -X`가 X11에 쓰는 loopback 6010~6099 포트는 판정하지 않습니다. 이 호스트의 `ssh` client 인자도 읽습니다. `-R`, `-w`, `RemoteForward`, `Tunnel`은 원격 호스트에서 이 호스트로 들어오는 길을 엽니다. `-L`과 `-D`는 흔해서 판정하지 않습니다. `~/.ssh/config`의 `RemoteForward`는 인자에 없어 보이지 않습니다.

`ssh.extra_sshd`는 sshd listener마다 cgroup을 읽습니다. ssh 서비스 밖의 sshd는 자기 설정과 로그 파일을 쓸 수 있어, 그 로그인이 journal에 남지 않을 수 있습니다. 컨테이너 안의 sshd는 판정하지 않습니다. `proc.socket_shell`은 process의 표준 입력이나 출력이 TCP 연결이면 warn입니다. `bash -i >& /dev/tcp/<host>/<port>`가 이 모양을 만듭니다. 표준 오류만 소켓으로 쓰는 daemon은 판정하지 않습니다. `proc.raw_socket`은 `/proc/net/packet`, `/proc/net/raw`, `/proc/net/raw6`를 읽습니다. 수동형 백도어는 listen 포트 없이 이런 소켓에서 특정 packet을 기다립니다. `systemd-networkd`처럼 dpkg 패키지에 속한 process는 판정하지 않습니다. `proc.remote_share`는 실행 파일 이름으로 이 도구들을 찾습니다. 연결이 없는 도구도 다시 연결할 수 있으므로 연결 상태로는 판정하지 않습니다. 근거에는 `/run/systemd/sessions`에서 읽은 로그인 세션이 나오고, 그 세션이 끝났으면 그 사실도 함께 나옵니다. `audit.accept`는 점검 단위로 적용되므로 systemd system 서비스로 둔 터널 도구는 판정하지 않습니다.

`kernel.taint`는 `/proc/sys/kernel/tainted`와 `/sys/module/*/taint`를 읽습니다. 근거에는 taint가 있는 모듈과 `/lib/modules` 아래의 파일이 나옵니다. 그 아래에 파일이 없는 모듈은 다른 경로에서 넣은 것입니다. GPU 드라이버 같은 DKMS 모듈도 taint를 남기므로 warn만 냅니다. 상용(P)과 livepatch(K) 표시는 판정하지 않습니다. 커널은 재부팅 전까지 taint를 남깁니다. `kernel.lsm`은 `/sys/kernel/security/lsm`, `/sys/module/apparmor/parameters/enabled`, `/sys/fs/selinux/enforce`를 읽습니다. LSM 목록을 읽지 못하면 `skip`입니다. 근거에는 `/sys/kernel/security/lockdown`도 나오지만 lockdown 모드는 판정을 바꾸지 않습니다. AppArmor와 SELinux 가운데 하나라도 강제 적용 중이면 `pass`이고, 목록에 있는 모듈의 상태를 읽지 못하면 그 모듈은 강제 적용 중으로 보지 않습니다. AppArmor는 `/sys/kernel/security/apparmor/profiles`에서 enforce 모드인 프로필 수도 읽으며, 하나도 없으면 강제 적용 중이 아닙니다. 이 목록은 root만 읽을 수 있습니다. 읽지 못하면 AppArmor가 강제 적용 중인지 알 수 없으므로, SELinux가 강제 적용 중이 아니면 `pass`가 아니라 `skip`입니다. 기본 Ubuntu도 `[none]`을 보고하므로, 판정에 넣으면 기본 설정의 호스트도 warn이 되기 때문입니다. `file.pkg_modified`는 `openssh-server`, `sudo`, `procps`, `coreutils`, `libpam-modules` 등 패키지 18개의 binary와 PAM 모듈의 MD5를 `/var/lib/dpkg/info/*.md5sums`와 비교합니다. `dpkg-divert`로 옮긴 경로는 건너뜁니다. dpkg가 없는 호스트는 `skip`입니다. `file.suid`는 root PATH 디렉터리와 `/usr/local/bin`, `/usr/local/sbin`의 바로 아래 항목만 읽습니다. 하위 디렉터리와 `/opt`, 홈 디렉터리 같은 그 밖의 경로는 보지 않습니다. 다른 디렉터리를 가리키는 symlink 디렉터리는 한 번만 읽습니다. 항목이 파일을 가리키는 symlink이면 대상 파일을 봅니다. symlink를 실행하면 대상의 setuid bit와 capability가 적용되기 때문이며, 대상이 이 디렉터리들 밖에 있어도 봅니다. setuid나 setgid bit, 또는 `security.capability` xattr이 있는 일반 파일이 대상이며, dpkg 패키지에 속한 파일은 판정하지 않습니다. dpkg 기록이 없는 호스트에서는 rpm 기록이 있으면 대상마다 `rpm -qf`로 소속을 묻습니다. 둘 다 없거나 rpm이 답하지 못하면 `skip`입니다. 한 디렉터리에서는 항목을 20000개까지만 읽고, 그보다 많은 디렉터리는 경고에 이름을 적습니다. 어느 파일의 capability도 읽지 못하면 `pass`가 아니라 `warn`이나 `skip`입니다.

`file.root_exec`는 `/etc/crontab`, `/etc/cron.d/*`, root crontab(`/var/spool/cron/crontabs/root` 또는 `/var/spool/cron/root`)을 읽습니다. `/etc/systemd/system` 바로 아래의 `*.service` 파일과 `/etc/cron.hourly`, `/etc/cron.daily`, `/etc/cron.weekly`, `/etc/cron.monthly` 바로 아래의 스크립트도 읽습니다. cron 디렉터리에서는 `run-parts`가 실행하는 파일만 봅니다. 실행 권한이 있어야 하고, Debian 계열에서는 이름이 영문자, 숫자, `_`, `-`로만 이루어져야 합니다. 그 밖의 배포판에서는 `~`, `.rpmsave`, `.rpmnew` 같은 접미사가 붙은 파일을 뺍니다. root 작업만 봅니다. 사용자 칸이 `root`인 cron 줄, root crontab, `User=`가 없거나 `User=root`인 unit입니다. unit에서는 `ExecStart`, `ExecStartPre`, `ExecStartPost`, `ExecStop`, `ExecStopPost`, `ExecReload`를 읽습니다. 대상은 systemd 접두 문자(`-`, `@`, `+`, `!`, `:`)를 뗀 명령의 첫 낱말입니다. `/usr/bin/python3 /opt/job.py`처럼 shell이나 인터프리터로 실행하는 작업은 그 뒤에 절대 경로로 적힌 스크립트도 봅니다. `-c`, `-e`, `-m` 뒤의 값과 상대 경로 스크립트는 보지 않습니다. `python3 -W ignore`, `perl -I /opt/lib`처럼 값을 받는 option의 값은 스크립트로 읽지 않습니다. `bash -i`에 `--rcfile`이나 `--init-file`로 준 초기화 파일도 봅니다. bash는 대화형일 때만 이 파일을 읽으므로 `-i`가 없으면 보지 않습니다. `bash -i`는 스크립트보다 이 파일을 먼저 실행하기 때문입니다. symlink는 풀어서 실제 파일을 봅니다. 디렉터리는 작업에 적힌 경로에서 실제 파일까지 가며 지나는 것을 `/`부터 모두 보고, symlink가 놓인 디렉터리도 봅니다. 그 가운데 하나에 쓸 수 있으면 그 아래 항목을 바꿔 root가 실행할 파일을 바꿀 수 있습니다. 둘 중 하나에 다른 사용자가 쓸 수 있거나 소유자가 root가 아니면 `fail`입니다. `sh -c`나 `cd /srv && ./run`처럼 첫 낱말이 절대 경로가 아닌 명령은 판정하지 않으며, shell wrapper 안쪽의 명령도 해석하지 않습니다. 경로에 변수(`$`, `%`)가 있거나 실행할 파일이 없는 명령도 판정하지 않고, 그 수를 경고로 알립니다. `/etc/systemd/system`의 drop-in(`*.service.d/*.conf`)은 이름 순서로 본문 뒤에 읽으며, drop-in이 바꾼 `User=`와 명령을 따릅니다. `/etc`에 drop-in만 있는 unit은 본문을 `/usr/lib/systemd/system`에서 읽습니다. `User=`가 root가 아닌 unit에서는 접두 문자 `+`나 `!`가 붙은 명령만 봅니다. systemd가 이 명령을 root로 실행하기 때문입니다. drop-in이 없는 `/usr/lib/systemd/system`의 unit, `/run`의 drop-in, 사용자 crontab은 읽지 않습니다. systemd timer가 깨우는 unit도 그 파일이 `/etc/systemd/system` 바로 아래에 있을 때만 읽습니다. 파일의 group은 읽지 않으므로, group이 root여도 group이 쓸 수 있으면 `warn`입니다. 읽지 못한 작업 파일과 대상은 경고에 이름을 적습니다.

`persist.changed`는 로그인, 부팅, 정해진 시각에 명령을 실행하는 파일을 읽습니다. 파일마다 mtime과 ctime 가운데 늦은 쪽을 봅니다. `systemctl enable`이 만든 symlink도 파일로 셉니다. 바뀐 때로부터 1시간 안에 dpkg가 그 파일의 패키지 목록을 고쳤다면 패키지 업그레이드가 바꾼 것이라 판정하지 않고, 그 수를 경고로 알립니다. 근거에는 바뀌기 바로 전의 `wtmp` 로그인이 나옵니다. `docker.escape`는 docker socket으로 실행 중인 컨테이너를 읽습니다. socket은 `edc ctr`과 같은 순서로 고르므로 `DOCKER_HOST`와 rootless Docker 같은 docker context가 적용됩니다. socket을 고르지 못하면 `docker.escape`는 그 이유와 함께 `skip`입니다. 호스트 `/`를 읽기 전용으로 mount하거나 host network를 쓰는 것은 모니터링 컨테이너에서 흔해 판정하지 않습니다. docker 없이 containerd나 Kubernetes로 띄운 컨테이너는 `containerd.escape`가 읽습니다.

`containerd.escape`는 `/run/containerd/io.containerd.runtime.v2.task`와 `/run/k3s/containerd/io.containerd.runtime.v2.task` 아래의 `<namespace>/<id>/config.json`을 읽습니다. `moby` namespace는 docker가 만든 컨테이너라 `docker.escape`가 보므로 읽지 않습니다. 설정에 PID namespace가 없거나, 그 path가 가리키는 namespace가 호스트의 PID namespace이면 호스트 PID namespace를 쓰는 것으로 봅니다. path의 링크 대상을 호스트 PID namespace의 번호와 비교하므로 1번이 아닌 호스트 process를 가리켜도 찾습니다. 링크를 읽지 못하면 `/proc/1/ns/pid`만 호스트로 봅니다. pod의 pause 컨테이너와 PID namespace를 같이 쓰는 컨테이너는 호스트 PID namespace를 쓰지 않습니다. `SYS_ADMIN`, `SYS_MODULE`, `SYS_PTRACE`, `SYS_RAWIO`, `DAC_READ_SEARCH`를 모두 가지면 privileged로 봅니다. Kubernetes pod의 pause 컨테이너는 판정하지 않습니다. Kubernetes 노드에서는 CNI(예: `calico-node`)와 `kube-proxy` 같은 시스템 DaemonSet이 privileged로 실행되므로, 기본 구성에서도 이 점검은 warn입니다. 근거에서 그 컨테이너만 나온 것을 확인한 뒤 `accept`로 받아들일 수 있습니다. `docker.escape`와 같이 호스트 `/`를 읽기 전용으로 mount하거나 host network를 쓰는 것은 판정하지 않습니다. task 디렉터리가 하나도 없으면 `pass`이고, root가 아니어서 task 디렉터리를 나열하지 못하는 경우처럼 읽지 못하면 `skip`입니다. JSON이 아니거나 16MiB보다 큰 설정은 읽지 못한 수로 경고에 적고, 읽은 설정이 하나도 없으면 `skip`입니다. CRI-O와 podman 컨테이너는 읽지 않습니다.

`proc.unusual_exe`는 `/proc/<pid>/exe`를 읽습니다. 패키지를 업그레이드하면 실행 중인 daemon의 binary가 지워진 채 남으므로 `/usr`, `/bin`, `/sbin`, `/lib`, `/lib64` 아래에서 지워진 binary는 판정하지 않습니다. `runc`가 자기를 메모리에 복제해 실행하는 것도 판정하지 않습니다. 근거에는 시작 시각, 부모 process, 지워진 파일의 지금 상태가 나옵니다. 같은 경로에 새 파일이 있으면 그 process는 재시작하기 전까지 옛 binary로 돌고 있는 것이고, 경로에 파일이 없으면 파일을 지운 것입니다. 같은 규칙으로 `/proc/<pid>/maps`에서 지워진 공유 라이브러리를 찾습니다. `proc.preload`는 `/etc/ld.so.preload`와 `/proc/<pid>/environ`의 `LD_PRELOAD`를 읽습니다. 다른 사용자 process의 환경은 root만 읽을 수 있습니다. 호스트에 dpkg 기록이 있으면 근거에 미리 넣은 라이브러리마다 소속 패키지가 나옵니다. 어느 패키지에도 속하지 않은 라이브러리는 누가 직접 넣은 것입니다. 경로의 `/lib`와 `/usr/lib` 형태와 symlink의 대상까지 확인합니다.

`user.sudo_escape`는 `user.sudo_nopass`와 같은 sudoers 파일을 읽고, `NOPASSWD` 태그가 적용되는 명령만 판정합니다. 명령은 shell을 띄우거나 다른 명령을 실행할 수 있는 프로그램의 고정 목록에 있어야 합니다. 목록에는 shell, 편집기, pager, 인터프리터와 `find`, `tar`, `awk`, `env`, `systemctl`, `docker` 같은 도구가 있고, `python3.12`처럼 버전이 붙은 인터프리터 이름도 잡습니다. 규칙에 인자를 적지 않았거나 인자에 wildcard(`*`, `?`, `[...]`)가 있어야 합니다. 인자를 적지 않으면 sudo는 어떤 인자든 허용하고, wildcard는 그 자리에서 사용자가 고른 문자열과 맞습니다. 인자를 고정한 명령, 인자로 `""`를 준 명령, 부정한 명령(`!cmd`)은 판정하지 않습니다. `Cmnd_Alias` 이름은 펼치며, 펼치지 못한 이름을 쓴 규칙은 판정하지 않고 그 수를 경고로 알립니다. 명령 앞의 digest(`sha256:<digest> /bin/bash`)는 실행할 파일의 내용만 고정하므로 떼고 명령을 판정합니다. `NOPASSWD: ALL`은 `user.sudo_nopass`가 알리므로 이 점검은 다시 알리지 않습니다. `(bob)`처럼 root가 아닌 계정으로만 실행하게 한 규칙은 root shell을 주지 않으므로 판정하지 않습니다. 실행 계정 칸이 없거나 `root`, `ALL`, `#0`을 담으면 판정하고, `Runas_Alias` 이름은 root를 담을 수 있다고 봅니다. `(ALL, !root)`처럼 뒤의 항목이 root를 빼면 판정하지 않습니다. sudoers의 `runas_default` 설정은 읽지 않습니다. 목록에 없는 명령은 보지 않고, 규칙이 허용한 스크립트를 사용자가 고칠 수 있는지도 확인하지 않습니다.

계정 점검은 `/etc/passwd`를 읽습니다. `nsswitch.conf`가 `sss`, `ldap`, `winbind`, `nis`, `nisplus`, `hesiod`에서도 계정을 가져오면, 그 계정은 확인하지 않았다고 경고로 알립니다.

root로 실행하세요. root가 아니면 방화벽, `/etc/shadow`, `/etc/sudoers`, 다른 사용자의 홈 디렉터리를 읽지 못합니다. 이 점검은 `pass`가 아니라 `skip`으로 나옵니다.

macOS에서는 계정을 `dscl`로 로컬 Directory Services 노드(`/Local/Default`)에서 읽고, UID 501 이상을 사용자 계정으로 봅니다. 검색 경로에 LDAP나 Active Directory 노드가 있으면 그 계정은 확인하지 않았다고 경고로 알립니다. 방화벽은 Application Firewall(`socketfilterfw --getglobalstate`)과 pf(`pfctl -s info`, `pfctl -s rules`)를 읽습니다. Application Firewall은 앱마다 들어오는 연결을 거르므로, 켜져 있으면 loopback 밖에 열린 DB·제어 포트를 `fail`이 아니라 `warn`으로 알립니다. pf는 root로 실행할 때만 읽습니다. pf anchor 안의 규칙도 읽습니다. anchor에 조건 없는 규칙이 있으면 그 규칙이 들어오는 트래픽 전체의 처리를 바꿀 수 있어 pf를 판정하지 않습니다. 인터넷 공유가 넣는 규칙처럼 인터페이스나 주소를 지정한 anchor 규칙은 판정을 바꾸지 않습니다. root가 아니면 다른 사용자 process의 소켓이 보이지 않으므로, 열린 포트를 찾지 못한 `net.exposed`와 `net.ipv6_open`은 `pass`가 아니라 `skip`입니다. IP forwarding은 `net.inet.ip.forwarding`을 읽습니다. `/proc`, `/sys`, `wtmp`, journal, dpkg, cron, systemd unit, `/etc/shadow`를 읽는 점검(`login.*`, `history.tampered`, `proc.*`, `net.reverse_tunnel`, `ssh.extra_sshd`, `file.pkg_modified`, `file.suid`, `file.root_exec`, `kernel.*`, `user.empty_pass`, `user.root_groups`, `docker.escape`, `containerd.escape`)은 macOS에서 `skip`입니다.

macOS에서 `persist.changed`는 `/Library/LaunchDaemons`, `/Library/LaunchAgents`, 로그인 계정마다 `~/Library/LaunchAgents`를 읽습니다. `/etc/periodic/daily`, `/etc/periodic/weekly`, `/etc/periodic/monthly`, `/usr/lib/cron/tabs`, `/etc/sudoers`, `/etc/sudoers.d`, `/etc/pam.d`, `/etc/ssh/sshd_config`, `/etc/ssh/sshd_config.d`, `/etc/profile`, `/etc/zshrc`, `/etc/zprofile`과 계정의 shell 시작 파일도 읽습니다. `/System/Library`는 System Integrity Protection이 보호하므로 읽지 않습니다. 바뀐 launchd plist마다 그 plist가 실행하는 프로그램을 근거에 적습니다. 프로그램은 `plutil`로 읽은 `Program`이고, 없으면 `ProgramArguments`의 첫 값입니다. plist를 읽지 못하면 프로그램 줄만 빠집니다. macOS에는 dpkg와 `wtmp`가 없어 패키지 업그레이드를 거르지 않고, 근거에 로그인도 나오지 않습니다. 앱 업데이트가 launchd plist를 자주 다시 쓰므로 많은 Mac에서 이 점검은 warn입니다. 예상한 변경이면 `[audit]` 표의 `accept`에 `persist.changed`를 넣어 받아들일 수 있습니다. root가 아니면 `/usr/lib/cron/tabs`와 다른 계정의 홈을 읽지 못합니다.

`mac.sip`는 `/usr/bin/csrutil status`를, `mac.gatekeeper`는 `/usr/sbin/spctl --status`를 읽습니다. 두 명령 모두 root 없이 실행됩니다. 명령이 없거나 제한 시간 안에 끝나지 않거나 edc가 모르는 줄을 내면 그 이유와 함께 `skip`입니다. `spctl`은 Gatekeeper가 꺼져 있으면 0이 아닌 코드로 끝날 수 있어, 종료 코드보다 출력을 먼저 봅니다.

방화벽 점검은 `nft list ruleset`을 읽고, nft에 input chain이 없으면 `iptables-save`를 읽습니다. input 규칙과 그 규칙이 jump하는 chain을 순서대로 따라가, 따로 지정하지 않은 포트로 오는 새 TCP 연결을 막는지 봅니다. 포트, 주소, interface 조건이 있는 규칙은 판정하지 않으므로, 한 interface의 연결을 모두 허용하는 규칙이 있어도 결과는 바뀌지 않습니다. TCP만 버리는 규칙도 기본 차단으로 보지 않습니다. 이 호스트만 보므로 클라우드 보안 그룹이 포트를 막고 있을 수 있습니다. `fail`은 호스트 자체가 그 포트를 막지 않는다는 뜻입니다. `net.ipv6_open`은 IPv6 input을 따로 읽습니다. nft의 `ip6`·`inet` 표나 `ip6tables-save`입니다. IPv4만 막고 IPv6는 허용하는 호스트가 많습니다. 공인 IPv6 주소가 있을 때만 warn입니다. Tailscale의 `fd7a::/48` 같은 ULA 주소와 link-local 주소는 공인 주소로 보지 않습니다.

SSH 점검은 `sshd_config`와 `Include`한 파일을 읽고, sshd처럼 처음 나온 값을 씁니다. 근거에는 설정마다 파일과 줄 번호가 나옵니다. 처음 값에 밀려 무시되는 뒤의 줄도 함께 나옵니다. 그 줄을 고쳐도 적용되지 않기 때문입니다. 적용되는 값이 위험하면 그 줄에 권장 값과 이유가 붙습니다. `ssh.forwarding`은 `GatewayPorts`가 `yes`나 `clientspecified`이면 warn입니다. 그러면 `ssh -R`로 연 포트가 모든 인터페이스에서 들리기 때문입니다. `AllowTcpForwarding`이 `no`나 `local`이면 sshd가 `ssh -R`을 거부하므로 `GatewayPorts`는 판정하지 않습니다. `PermitTunnel`이 켜져 있어도 warn입니다. `ssh -w`가 두 호스트 사이에 네트워크 장치를 만들 수 있기 때문입니다. `AllowTcpForwarding yes`는 기본값이라 값만 보여 줍니다. `Match` 블록은 일부 연결에만 적용되므로 해석하지 않습니다. 실제 적용 값은 `sshd -T`로 확인하세요.

이미 확인한 결과를 받아들이려면 `config.toml`에 `[audit]` 표를 넣으세요.

```toml
[audit]
accept = ["net.ip_forward", "user.root_groups"]
allow_ports = [5432]
```

`accept`에는 위 표의 점검 이름을 씁니다. `patch.reboot`는 `edc check`의 `reboot` 점검으로 옮겼습니다. `accept`에 남아 있어도 설정은 유효하며, `edc audit`이 안내를 출력합니다. `allow_ports`에 넣은 포트는 `net.exposed`가 판정하지 않고 경고로 알립니다. 없는 점검 이름이나 1~65535 밖의 포트가 있으면 설정이 잘못된 것으로 처리됩니다.

받아들인 결과는 보고서에서 사라지지 않습니다. `skip`으로 나오고 요약 앞에 `받아들임 (fail)` 같은 표시가 붙습니다. 표시는 언어 설정을 따릅니다. JSON에서는 `metrics.accepted`가 `true`이고 `metrics.accepted_status`에 원래 상태가 남습니다. 받아들인 결과는 종료 코드를 바꾸지 않습니다.

`sudo edc audit`로 실행하면 root의 설정 파일(예: `/root/.config/edc/config.toml`)을 읽습니다. `[audit]` 표는 그 파일에 넣으세요.

`edc audit`는 패키지 버전을 CVE와 대조하지 않습니다. 파일 시스템 전체를 훑지 않고, 찾은 문제를 고치지도 않습니다.

## 서비스 보기 (Linux)

`edc svc <unit>`은 systemd service 하나를 한 화면에 보여 줍니다. unit 상태, process, fd, 소켓, journal을 읽기만 하고, unit을 시작·중지·reload하지 않습니다.

```bash
sudo edc svc nginx
sudo edc svc -v nginx.service   # process 행, fd 행, 소켓, journal 줄 추가
sudo edc svc --json - nginx     # 보기마다 결과 하나
```

option은 unit 이름 앞에 둡니다. `nginx`와 `nginx.service`는 같은 unit입니다. 이름에는 영문자, 숫자, `:_.@-`만 쓸 수 있고, `.timer`나 `.socket` 같은 다른 unit 종류는 받지 않습니다.

| 결과 | pass | warn | fail |
|---|---|---|---|
| `svc.state` | unit이 active이고 재시작이 없음 | active지만 재시작했거나, 다른 상태임 | unit이 failed이거나 systemd가 unit을 불러오지 못함 |
| `svc.processes` | unit cgroup의 process를 CPU%, RSS와 함께 보여 줌 | | |
| `svc.fd` | 모든 process가 soft fd 한계의 80% 미만을 씀 | 한계의 80% 이상을 쓰는 process가 있음 | |
| `svc.listen` | unit process가 가진 TCP·UDP 소켓을 보여 줌 | | |
| `svc.journal` | 이 unit의 journal에 오류 줄이 없음 | 오류 줄이 있고, 마지막 5줄을 보여 줌 | |

process 목록은 main process를 맨 앞에 두고 최대 10행까지 보여 줍니다. 개수와 RSS는 unit cgroup의 모든 process를 셉니다.

root로 실행하세요. root가 아니면 다른 사용자의 fd, 소켓 주인, 전체 journal을 읽지 못합니다. 이 결과는 `pass`가 아니라 `skip`으로 나옵니다. process가 없는 unit은 process 관련 결과가 `skip`입니다.

systemd만 쥔 소켓(socket activation)은 unit process의 것이 아니어서 보여 주지 않습니다.

macOS나 systemd가 없는 Linux에서는 `skip` 하나를 내고 0으로 끝납니다. unit이 없으면 오류를 쓰고 1로 끝납니다. `fail` 결과가 있어도 1, 사용법 오류는 2입니다.

### 서비스 목록

unit 없이 `edc svc`를 실행하면 service 목록을 보여 줍니다. 실패한 service가 먼저 오고, 그다음 시작 중이거나 재시작을 기다리는 service, 재시작 기록이 있는 service 순입니다. 실행 중이 아닌 service는 `--all`을 줄 때만 보입니다.

```bash
edc svc               # 목록. 터미널에서는 화면으로 열림
edc svc --all         # 실행 중이 아닌 service도 포함
edc svc --json -      # 목록이 metrics.services에 들어감
```

터미널에서는 목록이 2초마다 갱신됩니다. `↑`/`↓`로 고르고, `Enter`로 열고, `Esc`로 돌아옵니다. `/`는 이름 필터, `f`는 실패한 service만 보기, `a`는 `--all` 전환, `r`은 목록 다시 읽기, `q`는 종료입니다. 연 service에는 `edc svc -v <unit>`과 같은 결과가 나오고, `r`로 다시 읽습니다.

pipe나 `--json`에서는 `svc.list` 결과 하나와 표를 출력합니다. 실패한 service가 있으면 결과는 `fail`, exit code는 1입니다. 시작 중이거나 재시작을 기다리는 service가 있으면 `warn`입니다. 목록은 root 없이 읽지만, 연 service는 위와 같이 root가 필요합니다.

<a id="container-보기-linux"></a>
<a id="container-보기-linux와-macos"></a>

### launchd job (macOS)

macOS에서 `edc svc`는 systemd unit 대신 launchd job을 읽습니다.

```bash
edc svc                          # 실행 중인 job과 실패한 job, 실패한 것이 먼저
edc svc --all                    # Apple job, 열린 앱, 쉬는 job까지
edc svc com.example.sync         # job 하나
sudo edc svc com.example.daemon  # system daemon
```

목록은 `launchctl list`에서 읽습니다. 돌고 있지 않으면서 양수 종료 코드로 끝난 job은 `check`와 같이 실패입니다. 신호로 끝난 job은 실패가 아닙니다. 기본 목록은 `com.apple.*` job, 열린 앱(`application.*`), 돌지 않고 0으로 끝난 job을 뺍니다. 실패한 job은 늘 보입니다.

job 하나를 볼 때는 `gui/<uid>`, `user/<uid>`, `system` domain에서 찾고, root로 실행하면 `system`부터 찾습니다. 결과는 세 가지입니다.

- `svc.state`: `launchctl print`의 상태, PID, 실행 횟수, 마지막 종료와 함께 plist, 프로그램, 인자를 보여 줍니다. 비밀 인자는 가립니다. 돌고 있지 않으면서 양수 종료 코드로 끝난 job은 실패입니다.
- `svc.process`: 실행 중인 process의 CPU, 메모리, 열린 fd, 대기 포트입니다. `next`는 `edc proc <pid>`입니다.
- `svc.log`: `StandardErrorPath` 파일의 마지막 20줄입니다. 없으면 `StandardOutPath`를 읽습니다. 둘 다 없으면 `next`로 unified log를 보는 `log show` 명령을 알려 줍니다.

이 출력의 `Collection:` 줄은 [관측 명령의 수집 범위](observe-collection.ko.md)에서, 터미널 폭에 맞춘 표시는 [한 번 출력하는 관측 결과](observe-output.ko.md)에서 설명합니다.

## Process 보기 (Linux와 macOS)

`edc proc <pid|이름>`은 process 하나를 한 화면에 보여 줍니다. 읽기만 하고 아무것도 바꾸지 않습니다.

```bash
edc proc 1234
sudo edc proc nginx      # 이름이 nginx인 process가 여럿이면 CPU를 많이 쓰는 순서로 보여 줍니다
edc proc -v 1234         # 명령행 전체
```

| 결과 | 보여 주는 것 | 경고 조건 |
|---|---|---|
| `proc.process` | PID, 이름, 사용자, 실행 시간과 시작 시각, 명령행, 부모, 작업 디렉터리, thread 수. Linux에서는 실행 파일, 그 파일의 dpkg 패키지, 로그인 세션도 | zombie이거나(`next`는 부모를 가리킵니다) D 상태로 I/O를 기다릴 때 |
| `proc.resources` | 0.5초 동안의 CPU, 메모리와 RSS | |
| `proc.fd` | 종류별 열린 fd 수, Linux에서는 soft limit 대비 사용률, 지워졌지만 아직 열린 파일 | fd 한도의 80% 이상을 쓸 때 |
| `proc.sockets` | 대기 포트, 상태별 연결 수, 연결이 많은 상대 | `CLOSE_WAIT` 연결이 10개 이상일 때 |
| `proc.cgroup` | cgroup v2 경로, `memory.max` 대비 메모리 사용량, OOM kill, CPU 제한 횟수. Linux에서만 읽습니다. | 메모리가 `memory.max`의 80% 이상이거나 OOM kill이 있었을 때 |

명령행의 비밀 옵션과 URL 인증 정보는 `edc listen`과 같은 규칙으로 가립니다. `-v`가 없으면 명령행을 200자 한 줄로 보여 줍니다. 명령행이 더 길면 앞과 끝을 남기고 가운데를 ` … `로 줄입니다. 이때 JSON에서는 `proc.process`의 `metrics.command_truncated`가 `true`이고, `next`는 `edc proc -v <pid>`입니다. process의 대기 포트로 들어온 연결은 상대 주소로, 나간 연결은 상대 주소와 포트로 묶습니다. Linux에서는 `/proc/<pid>`와 그 process의 network namespace에서 본 TCP 표를 읽으므로 container process는 자기 연결이 보입니다. macOS에서는 `lsof`로 fd와 소켓을 읽습니다. root가 아니면 다른 계정의 fd와 소켓은 `skip`입니다. 지워진 파일은 process가 닫을 때까지 디스크 공간을 차지합니다. memfd와 `/dev/shm` 파일은 세지 않습니다. edc는 끝에 그 process가 아직 PID를 쥐고 있는지 확인합니다. Linux에서는 읽는 동안 `/proc/<pid>`를 열어 두고, macOS에서는 `kern.proc.pid`의 시작 시각을 마이크로초까지 대조합니다. 그 사이에 process가 끝났으면 세부 정보가 비었거나 다른 process의 것일 수 있으므로, 결과를 내지 않고 1로 끝납니다. 그 사이에 zombie가 된 process도 끝난 것으로 봅니다. PID를 주면 CPU 표본을 뜨기 전에 처음 확인하고, 이름을 주면 표본을 뜬 뒤에 확인하며 표본의 시작 시각과 대조합니다. 그래서 이름으로 고를 때는 Linux에서는 같은 clock tick 안에, macOS에서는 같은 초 안에 그 PID를 다시 쓴 process를 가르지 못합니다.

Linux에서 `proc.process`는 process가 어디서 왔는지도 보여 줍니다. `exe`는 실행 파일입니다. `패키지`는 이 파일을 가진 dpkg 패키지와, dpkg가 그 패키지를 마지막으로 설치하거나 업그레이드한 시각입니다. 이 시각은 `/var/lib/dpkg/info`에 있는 그 패키지 파일 목록의 수정 시각입니다. 이 파일을 가진 패키지가 없으면 `없음`으로 표시하고, dpkg가 없는 host에서는 `패키지` 줄이 없습니다. `세션`은 process를 띄운 로그인 세션입니다. 사용자, 원격 host, 서비스, 시작 시각을 `/run/systemd/sessions`에서 읽습니다. 사용자가 로그아웃했는데 process가 아직 돌고 있으면 그 사실도 표시합니다. system 서비스처럼 로그인 세션 밖에서 뜬 process에는 `세션` 줄이 없습니다.

이 출력의 `Collection:` 줄은 [관측 명령의 수집 범위](observe-collection.ko.md)에서, 터미널 폭에 맞춘 표시는 [한 번 출력하는 관측 결과](observe-output.ko.md)에서 설명합니다.

## 예약 작업 (Linux와 macOS)

`edc jobs`는 예약 작업과 마지막 실행 결과를 보여 줍니다. 아무것도 바꾸지 않습니다.

```bash
edc jobs
sudo edc jobs -v   # 모든 작업, 사용자 crontab과 launchd daemon까지
```

| 원천 | 읽는 곳 | 마지막 실행 결과 |
|---|---|---|
| `jobs.timers` (Linux) | 켜진 systemd timer, timer와 그 service의 `systemctl show` | service의 `Result`입니다. `success`가 아니면 실패이고, `next`는 `journalctl -u <service>`입니다. 한 번도 돌지 않은 service는 결과가 없습니다. |
| `jobs.cron` (Linux) | `/etc/crontab`, `/etc/cron.d`, `/var/spool/cron`의 사용자 crontab, `/etc/cron.{hourly,daily,weekly,monthly}` | 없습니다. cron은 결과를 남기지 않습니다. |
| `jobs.launchd` (macOS) | `/Library/LaunchDaemons`, `/Library/LaunchAgents`, `~/Library/LaunchAgents`에서 `StartInterval`이나 `StartCalendarInterval`이 있는 plist | `launchctl list`의 마지막 종료 상태입니다. 양수 종료 코드는 실패입니다. 신호로 끝난 job은 `check`와 같이 실패로 보지 않습니다. |

실패한 작업은 맨 위에 나오고 종료 코드를 1로 만듭니다. 실패한 작업이 있으면 기본 출력은 실패한 작업만 보여 줍니다. 모든 작업은 `-v`로 봅니다. root가 아니면 사용자 crontab을 읽지 못하고, `launchctl list`는 현재 세션의 agent만 알려 줍니다.

이 출력의 `Collection:` 줄은 [관측 명령의 수집 범위](observe-collection.ko.md)에서, 터미널 폭에 맞춘 표시는 [한 번 출력하는 관측 결과](observe-output.ko.md)에서 설명합니다.

## Container 보기 (Linux와 macOS)

`edc ctr <container>`는 Unix socket으로 Docker Engine API를 읽어 container 하나를 보여 줍니다. Docker CLI를 실행하거나 container 상태를 바꾸지 않습니다.

상세에는 container의 마운트도 나오고, `docker compose`가 만든 container면 compose 프로젝트도 나옵니다. `ctr.mounts`는 마운트마다 `원본 → container 경로 · 종류 · rw`를 한 줄씩 보여 줍니다. 원본은 bind mount면 host 경로입니다. tmpfs는 host 경로가 없으므로 원본 자리에 `tmpfs`를 씁니다. 이름 있는 volume은 이름과 Docker가 만든 host 경로를 함께 보여 줍니다. `docker.sock`을 bind mount한 container는 호스트의 Docker를 제어할 수 있으므로 줄에 표시합니다. 모니터링이나 proxy 도구가 이 mount를 흔히 쓰므로 표시가 상태를 바꾸지는 않습니다. `ctr.compose`는 프로젝트, 서비스, `docker compose`를 실행한 디렉터리, compose 파일, Compose 버전을 보여 줍니다. Compose가 container를 만들 때 붙이는 label에서 읽습니다. label은 그 뒤에 바뀌지 않으므로 파일이 다른 곳으로 옮겨졌을 수 있습니다. Compose가 만들지 않은 container에는 `ctr.compose` 줄이 없습니다. `--json`에서는 `ctr.mounts`와 `ctr.compose`의 metrics에 같은 값이 들어갑니다.

```bash
edc ctr web
edc ctr -v 0123456789ab
edc ctr --json - web
edc ctr --collector-image edc-collector:amd64 web
```

다른 socket을 쓰려면 `DOCKER_HOST`에 절대 경로의 Unix socket URL을 지정합니다. edc는 docker CLI와 같은 순서로 socket을 고릅니다. `DOCKER_CONTEXT`, `DOCKER_HOST`, `docker context use`로 고른 현재 context, 기본 socket 순입니다. `DOCKER_CONTEXT=default`는 `DOCKER_HOST`를 무시합니다. context의 endpoint는 `~/.docker/contexts`나 `$DOCKER_CONFIG/contexts`에서 읽습니다. OrbStack은 자기 socket을 이 방법으로만 알립니다. TCP·SSH·TLS endpoint를 쓰는 context나 `DOCKER_HOST`는 오류를 냅니다. credential 파일은 읽지 않습니다. 기본 socket은 Linux에서는 `/var/run/docker.sock`이고, macOS에서는 `~/.docker/run/docker.sock`이 있으면 그 경로, 없으면 `/var/run/docker.sock`입니다.

기본 상세 조회는 읽기 전용 GET 요청만 보냅니다. Docker API 1.41부터 1.51까지 협상합니다. 개별 요청은 5초로 제한하고, 기본 전체 제한은 15초입니다.

| 결과 | 기본 API 조회 | collector opt-in |
|---|---|---|
| `ctr.state` | 상태, 재시작, health, 종료 코드 | 기존 결과를 유지합니다. |
| `ctr.image` | 현재 이미지 참조와 image ID | 기존 결과를 유지합니다. |
| `ctr.processes` | Docker top API의 process, CPU, RSS. OrbStack VM의 busybox `ps`가 `pcpu`를 거부하면 `pid,rss,time,etime,args`로 다시 묻고, CPU를 누적 CPU 시간과 실행 시간으로 초 단위까지 셈합니다. | 기존 결과를 유지합니다. daemon이 그 밖의 이유로 요청한 열을 거부하면 오류를 표시합니다. |
| `ctr.limits` | API 필드가 있으면 memory, 한도, CPU throttle, pids | container cgroup 수명 동안의 OOM·oom_kill 누적 횟수 |
| `ctr.fd` | 제공하지 않음 | 대상 cgroup process별 FD 수와 soft limit |
| `ctr.listen` | publish한 port 설정 | 대상 process FD가 소유한 TCP·UDP listener의 주소와 port |
| `ctr.log` | 마지막 50줄과 그중 마지막 오류 5줄 | 기존 결과를 유지합니다. |
| `ctr.disk` | writable layer 크기와 log rotation 설정 | 허용된 log 파일의 크기 |

기본 조회는 Docker Engine API 정보만 사용합니다. `--collector-image <local-image>`를 상세 요청에 주면 추가 Linux 지표를 수집합니다. 선택한 Docker daemon에 이미지가 있어야 합니다. edc는 immutable image ID, Linux platform, daemon architecture, protocol label을 확인합니다. 이미지를 자동으로 pull·build·publish하지 않습니다. TUI 목록 갱신은 helper를 만들지 않습니다. `Enter`로 상세를 열거나 상세에서 `r`로 다시 읽을 때 실행합니다.

collector는 daemon의 Linux host에서 실행됩니다. macOS client도 Unix socket을 통해 Linux daemon VM을 조회할 수 있습니다. daemon은 rootful Linux와 cgroup v2를 사용해야 합니다. helper는 UID 0으로 실행하고 모든 capability를 제거한 뒤 `SYS_PTRACE`, `DAC_READ_SEARCH`만 추가합니다. host PID·cgroup namespace, `network none`, read-only root filesystem을 사용하고 Docker log driver를 `none`으로 설정합니다. `SYS_ADMIN`, privileged mode, Docker socket mount, host root mount는 사용하지 않습니다.

helper는 `/sys/fs/cgroup`을 read-only로 mount합니다. log driver가 `json-file` 또는 `local`이고 경로 검사를 통과하면 해당 container의 log 파일 하나만 read-only로 mount합니다. helper는 `fstat`으로 파일 metadata만 읽고 log 내용은 읽지 않습니다. rootless daemon, user namespace mode, cgroup v1은 지원하지 않습니다. LSM이나 Enhanced Container Isolation 정책은 권한을 거부할 수 있습니다. edc는 권한을 넓혀 재시도하지 않습니다.

측정 JSON은 attach stream으로만 전달합니다. metric을 DB, 파일, Docker log에 저장하지 않습니다. Docker Engine에는 helper image와 임시 container metadata·event가 남을 수 있습니다. 정리가 성공하면 helper container를 제거합니다. 정리에 실패하면 report에 helper 이름과 ID를 표시합니다. 직접 제거하기 전에 그 ID를 확인하세요.

각 collector metric은 상태를 담고, 수집이 불완전하거나 불가능하면 사유도 담습니다. collector가 실패해도 기존 API 결과는 유지합니다. PID가 0인 container는 FD·listener·OOM을 읽을 수 없지만, 경로가 허용된 log 파일 크기는 읽을 수 있습니다. IPv6 wildcard의 coverage나 accept queue 한도는 추정하지 않습니다.

repository root에서 daemon architecture에 맞는 helper binary를 만듭니다.

```bash
make collector-build COLLECTOR_ARCH=amd64
make collector-build COLLECTOR_ARCH=arm64
```

이 target은 local binary만 만듭니다. image는 자동으로 build·pull·publish하지 않습니다. `collector.Dockerfile`은 `scratch`와 선택한 binary만 사용합니다. 아래 명령은 Docker build context에 Dockerfile과 binary만 넣습니다. `.env`와 credential 파일은 context에 들어가지 않습니다.

```bash
set -eu
arch=amd64
collector_context="$(mktemp -d)"
trap 'rm -rf "$collector_context"' EXIT
mkdir -p "$collector_context/bin"
cp collector.Dockerfile "$collector_context/"
cp "bin/edc-collector-linux-$arch" "$collector_context/bin/"
docker build --platform "linux/$arch" --build-arg "TARGETARCH=$arch" \
  -f "$collector_context/collector.Dockerfile" -t "edc-collector:$arch" "$collector_context"
```

arm64 daemon이면 `arch=arm64`로 바꾸세요. daemon과 architecture가 같은 image tag를 상세 요청에 지정하세요.

```bash
edc ctr --collector-image edc-collector:amd64 web
edc ctr --collector-image edc-collector:amd64 --json - web
```

최소 capability와 mount의 실제 동작은 Docker daemon에서 검증하지 않았습니다. live 검증 전 사용자 확인을 받으세요. Unix socket, local image ID와 protocol label, 대상 container ID, capability, 정확한 mount source, 고유 helper 이름과 cleanup 대상을 먼저 제시하세요.

누락된 API 필드의 이유를 표시하고 값을 0으로 바꾸지 않습니다. 일부 한도 정보만 있어도 그 값을 표시합니다. 자원 한도 필드가 모두 없으면 `ctr.limits`는 `skip`이고, 수집한 OOM 값은 계속 표시합니다.

목록은 실패한 container, 주의가 필요한 container, 재시작 기록이 있는 container 순서로 표시합니다. 코드 0으로 끝난 container는 `--all`을 줄 때만 나옵니다.

```bash
edc ctr
edc ctr --all
edc ctr --json -
```

목록은 version 요청 1회와 목록 요청 1회를 보냅니다. 표시 대상마다 inspect를 1회, 실행 중 container마다 stats를 2회 요청합니다. 각 stats 단계는 최대 4개 요청을 병렬 처리합니다. CPU를 계산하려고 두 단계 사이에 전체에서 한 번 1초 기다립니다. 로그, process, writable layer 크기는 조회하지 않습니다. `--collector-image`가 있어도 목록이나 refresh는 helper를 만들지 않습니다.

목록에는 CPU%, raw 메모리 사용량과 설정 한도, 메모리 비율, 현재 PIDs가 표시됩니다. 알 수 없는 값은 `n/a`, 중지된 container는 `—`, 설정상 한도가 없는 메모리는 `∞`로 표시됩니다. 메모리 사용량은 Docker의 `memory_stats.usage` 원본이며 cache를 빼지 않습니다. 터미널 폭이 넓어지면 남은 공간에 따라 NET I/O, BLOCK I/O, 재시작 횟수, 가동 시간, image 열을 개별 추가합니다. 터미널 화면의 키는 `edc svc`와 같습니다. `Enter`로 container를 열고 `Esc`로 돌아옵니다.

pipe나 `--json`에서는 `ctr.list` 결과 하나와 표를 출력합니다. 실패한 container가 있으면 결과는 `fail`, exit code는 1입니다. 재시작 중, 일시 중지, unhealthy, 생성만 된 container가 있으면 `warn`입니다. socket 권한 오류는 `skip`입니다.

## 최근 호스트 변경 (Linux)

`edc changes`는 지정한 시간 범위 안에서 Linux 호스트에 일어난 변경을 보여 줍니다. 패키지 로그, `/etc` 아래 파일의 mtime, systemd unit 상태만 읽고, 아무것도 바꾸지 않으며 외부로 보내지 않습니다. 1초 안에 끝납니다.

```bash
edc changes                     # 최근 24시간
edc changes --since 2h          # 최근 2시간
edc changes -v                  # 최근 50건에서 자르지 않고 모두
edc changes --json -            # 모든 변경을 metrics.events에 담음
```

원천마다 결과 한 줄을 먼저 출력하고, 이어서 모든 변경을 합친 표를 최근 것부터 출력합니다.

| 결과 | 원천 |
|---|---|
| `changes.packages` | `/var/log/dpkg.log`, `/var/log/dnf.rpm.log`, `/var/log/yum.log`와, 압축되지 않았거나 `.gz`·`.zst`로 압축된 회전 로그 |
| `changes.etc` | `/etc` 아래 파일과 symlink의 mtime |
| `changes.services` | service unit마다 마지막 시작 시각과 재시작 횟수 |

부팅이 시간 범위 안에 있으면 표에 `boot` 한 줄이 나옵니다. 부팅 중에 시작한 service는 이 줄로 묶습니다.

원천을 읽지 못하면 결과는 이유와 함께 `skip`입니다. `skip`은 바뀐 것이 없다는 뜻이 아닙니다. 모든 원천을 읽으려면 root로 실행하세요. root가 아니면 `/etc` 아래 일부 디렉터리와 일부 패키지 로그를 읽지 못합니다.

`edc changes`는 회전된 로그 중 `.gz`와 `.zst`를 풀어 읽습니다. `.xz`나 `.bz2` 같은 다른 압축 로그는 풀지 않고, 시간 범위 시작보다 새로우면 경고로 알립니다. `/etc`는 파일 내용이 아니라 mtime만 읽으므로 파일 안에서 무엇이 바뀌었는지는 보이지 않습니다. systemd는 unit마다 시작 시각을 하나만 남기므로, 여러 번 재시작한 unit은 마지막 시작 시각과 재시작 횟수로 보입니다. `/etc`는 항목 20000개에서 멈추고 `warn`으로 알립니다. `dnf history`와 `journalctl`은 실행하지 않습니다.

이 출력의 `Collection:` 줄은 [관측 명령의 수집 범위](observe-collection.ko.md)에서, 터미널 폭에 맞춘 표시는 [한 번 출력하는 관측 결과](observe-output.ko.md)에서 설명합니다.

## 커널과 systemd 이벤트 (Linux)

`edc events`는 정한 기간의 커널 로그와 systemd journal을 읽어 장애 신호를 시간 순서로 정리합니다. 아무것도 바꾸지 않고 외부로 보내지 않습니다.

```bash
sudo edc events                 # 최근 6시간
sudo edc events --since 48h
sudo edc events -v              # 결과마다 근거가 된 기록과 시간순 기록 추가
sudo edc events --json -        # 범주마다 결과 하나
```

| 결과 | fail | warn |
|---|---|---|
| `events.window` | | |
| `events.oom` | 커널이 메모리 부족으로 프로세스를 죽임 | |
| `events.disk_io` | 디스크나 파일 시스템이 I/O 오류를 보고함 | |
| `events.fs_readonly` | 파일 시스템이 읽기 전용으로 바뀌거나 멈춤 | |
| `events.lockup` | CPU가 soft lockup이나 hard lockup에 머물렀거나, RCU가 stall을 보고했거나, workqueue가 멈춤 | |
| `events.oops` | 커널이 `BUG`, `Oops`, general protection fault, panic을 보고함 | 커널이 `WARNING`을 냈거나, 기간 안에 oops가 없는데 커널이 `D`, `L`, `M`, `B`로 tainted됨 |
| `events.link` | 네트워크 링크가 끊긴 뒤 다시 연결되지 않음 | 링크가 끊겼다가 다시 연결됨 |
| `events.units` | unit의 마지막 기록이 실패 결과임 | unit이 실패한 뒤 재시작했거나 3번 이상 재시작함 |
| `events.failed_units` | 지금 failed 상태인 unit이 있음. 기간 전에 실패한 unit도 포함 | |
| `events.journal_errors` | | 기간 안 journal에 오류 줄(priority `err` 이상)이 있음. 근거는 unit별 개수와 가장 많은 unit 10개의 마지막 줄 |
| `events.segfault` | | 프로세스가 segfault나 general protection fault로 멈춤 |
| `events.hung_task` | | task가 hung task 한도(기본 120초)보다 오래 막힘 |
| `events.hardware` | | 장치나 펌웨어가 오류를 알림: MegaRAID(PERC) 컨트롤러의 `CRIT`, `FATAL`, `DEAD` 이벤트, 정정되지 않은 PCIe AER 오류, fatal이나 recoverable인 APEI 오류, 정정되지 않은 EDAC 메모리 오류 |
| `events.clock` | | 벽시계가 1초 이상 점프함 |

`events.window`는 기간과 원천을 밝히고, `-v`를 주면 모든 범주의 최근 신호 50개를 시간 순서로 보여 줍니다. 다른 결과는 횟수와 마지막 기록, 최근 기록 20개까지를 보여 줍니다.

`events.failed_units`는 `systemctl list-units --state=failed`로 지금 상태를 묻습니다. 그래서 이틀 전에 실패해 아직 failed인 unit도 기본 6시간 창에서 보입니다. `events.journal_errors`는 기간 안의 `journalctl -p err`를 읽어 `_SYSTEMD_UNIT`으로, unit이 없는 줄은 syslog 이름으로 묶습니다. 커널 줄은 커널 범주가 이미 읽으므로 뺍니다. 오류 줄은 실패가 아니라 단서라 이 결과는 warn입니다. root나 `adm`, `systemd-journal` 그룹이 아니면 journalctl은 자기 기록만 보여 주므로 결과가 `skip`입니다. systemd가 PID 1이 아닌 호스트에서는 `events.failed_units`가 `skip`입니다.

`events.oops`는 `/proc/sys/kernel/tainted`도 읽습니다. `D`, `W`, `L`, `M`, `B` flag는 부팅 뒤 커널에 oops, warning, soft lockup, machine check, bad page가 있었다는 표시라, 그 시각의 로그가 기간 밖이어도 남습니다. 결과는 flag를 근거로 보여 줍니다. `P`, `O`, `E` 같은 module flag는 근거에만 나오고 결과를 바꾸지 않습니다.

커널 신호는 journal의 커널 기록에서 읽습니다. 그 기간에 journal의 커널 기록이 없으면 `/dev/kmsg`를 읽는데, `/dev/kmsg`에는 현재 부팅의 기록만 있습니다. unit과 시계 신호는 journal의 PID 1 기록에서 읽습니다. 시계 점프는 두 기록 사이에서 벽시계와 monotonic 시계가 1초 이상, 그리고 간격의 0.1%보다 크게 다를 때만 셉니다. 그래서 NTP slew는 세지 않습니다.

root나 `adm`, `systemd-journal` 그룹으로 실행하세요. 권한이 없으면 journalctl은 자기 기록만 보여 주고, `kernel.dmesg_restrict`가 `/dev/kmsg`를 막을 수 있습니다. 이때 결과는 `pass`가 아니라 `skip`으로 나옵니다. journalctl이 없으면 `events.units`와 `events.clock`이 `skip`입니다.

journal 기록은 20000개, journal 출력은 32 MiB, `/dev/kmsg` 기록은 100000개까지 읽습니다. 상한에 닿으면 `events.window`가 경고를 냅니다.

`edc events`는 로그 전체를 보여 주지 않습니다. 새 기록을 따라가지 않고, 애플리케이션 로그도 읽지 않습니다.


### macOS

macOS에서 `edc events`는 `/Library/Logs/DiagnosticReports`와 그 아래 `Retired` 폴더의 jetsam·패닉 보고서를 읽습니다. 이 보고서는 ReportCrash가 남깁니다. 보고서는 파일 이름이 아니라 첫 줄의 `bug_type`으로 고릅니다.

| 결과 | Fail | Warn |
|---|---|---|
| `events.window` | | |
| `events.panic` | 커널 패닉이 있었음 | |
| `events.jetsam` | | jetsam이 process를 종료함. 근거에 이유, 상주 메모리, 가장 큰 process를 보입니다 |

이유가 `per-process-limit`인 종료는 process 하나가 자기 메모리 한도를 넘은 것으로, macOS에서 흔하므로 warn으로 둡니다. 관리자 계정이면 보고서를 읽을 수 있고, 폴더를 읽지 못하면 `events.window`가 `skip`입니다. unified log에는 커널의 `memorystatus` 줄이 남지 않아 읽지 않습니다.

## 현재 범위

`top`, `info`, `doctor`와 개별 network probe는 Linux와 macOS를 지원합니다. Linux에서는 `/proc`, `/sys`, `ip`, `ss`, `ping`, `traceroute` 또는 `tracepath`, `/etc/resolv.conf`를 읽고, `resolvectl`이 있으면 `resolvectl status`를 evidence로 덧붙입니다. macOS에서는 system command adapter를 사용합니다. `capture`는 Linux와 macOS를 지원하고 `quality`는 macOS에서 `networkQuality`를, Linux에서 내장 응답성 측정을 실행하며 둘 다 측정한 경우에 `download_bps`, `upload_bps`, `responsiveness_rpm`, `base_rtt_ms`를 남기고, 측정하지 못한 값은 뺍니다. config URL 기본값은 Apple의 `https://mensura.cdn-apple.com/api/v1/gm/config`이고, `--server`나 `defaults.quality.server`로 바꿉니다. `server`를 비우면 기본값을 씁니다. 진단 command는 read-only 관측에 집중하며, DNS flush, interface reset, firewall 변경 같은 자동 복구는 하지 않습니다. `edc log`는 로그 파일, 회전 파일, 잠금 파일을 씁니다. `edc top --write`는 SQLite DB와 WAL 파일을 씁니다. `edc ai`는 `ai-resets.jsonl`과 `ai-claude.json`을 쓰고 Claude 사용량 API를 부릅니다.


## Listening port

`listen`으로 호스트 개요와 별도로 열린 port를 확인합니다. unix socket을 포함하려면 `--unix`나 `--all`을, 반복 관측하려면 `--watch`를 사용합니다. 대화형 터미널에서 `edc listen`은 기본으로 socket 브라우저를 엽니다. 한 번만 출력하려면 `-B`를 사용합니다. 키와 `listen.browse` 설정은 [Listening socket 탐색](listen-browse.ko.md)에서 설명합니다.

```bash
edc listen
edc listen --full
edc listen --watch -i 0.5 --duration 10s
```

포트, 프로토콜, 프로세스, 바인딩 범위, container가 같은 소켓은 한 행으로 묶습니다. 행 안에서는 주소와 PID만 다를 수 있습니다. 예를 들어 `0.0.0.0`과 `::`에 바인드한 `sshd`는 `0.0.0.0, ::` 한 행으로 나옵니다. loopback 소켓과 모든 주소에 바인드한 소켓은 같은 행에 묶지 않고, unix socket은 언제나 따로 나옵니다. ADDRESS 열의 폭은 가장 긴 주소 하나에 맞추고, 한 행의 주소가 그 폭에 들어가지 않으면 나머지 주소를 첫 주소 아래 줄에 적습니다. `-v`는 행에 묶인 소켓의 사용자, fd, queue 값을 이어 적으므로 행 수가 바뀌지 않습니다. 색을 쓰면 주소와 범위를 모든 주소는 노랑, 특정 주소는 청록, loopback은 회색으로 칠합니다. `--json`과 `--watch`의 변화 줄은 지금처럼 소켓마다 항목 하나를 냅니다. `--redact`를 쓰면 ADDRESS 열의 폭을 가린 주소에 맞추므로 열이 어긋나지 않습니다.

`--full`은 행마다 아래에 프로세스의 작업 디렉터리와 명령줄을 회색 줄로 붙입니다. 같은 `node`나 `python` 서버 여럿을 이 줄로 구분할 수 있습니다. 한 행의 프로세스들이 이 줄이 서로 다르면 줄을 모두 보여 주고, 줄마다 PID를 앞에 적습니다. `node`, `python`, `ruby`, `perl`, `php`는 스크립트 이름을 앞에 둡니다. 터미널에서는 화면 폭에 맞춰 줄을 자르므로 명령줄의 끝이 먼저 잘립니다. `--password`, `--token`, redis의 `--requirepass` 같은 옵션의 값과 URL의 암호는 `***`로 가립니다. `edc listen --json`은 읽을 수 있는 프로세스의 `args`와 `cwd`를 담습니다. root가 아니면 macOS에서는 다른 계정의 프로세스를, Linux에서는 다른 계정의 작업 디렉터리를 읽을 수 없습니다. `--full`은 `--watch`와 함께 쓸 수 없습니다.

컨테이너가 publish한 포트이면 행에 `→` 뒤로 그 컨테이너와 명령도 표시합니다(`OrbStack Helper (9378) → pg: docker-entrypoint.sh postgres`). 표에서는 명령을 40자에서 자릅니다. edc가 컨테이너 목록을 읽은 뒤 그 컨테이너가 멈추는 경우처럼 명령을 읽지 못하면 컨테이너 이름만 표시합니다. OrbStack과 `docker-proxy`는 컨테이너 대신 host에서 publish한 포트를 열기 때문에, 소켓의 process는 실제 서버가 아닙니다. edc는 Docker Engine에 publish한 포트를 묻고, 프로토콜, 포트, host 주소가 같은 소켓을 찾습니다. `--full`은 컨테이너 안의 포트, 이미지, 자르지 않은 명령도 표시합니다. Engine socket은 `edc ctr`과 같은 방법으로 찾습니다. Engine에 닿지 못하면 행에는 process만 나오고, `--json`의 `container_error`에 이유가 남습니다. OrbStack이 자기 자신을 위해 연 포트처럼 어느 컨테이너도 publish하지 않은 포트에는 process만 나옵니다.

`tailscaled`가 실행 중이면 로컬 socket에서 `tailscale serve` 설정도 읽습니다. Tailscale 주소에서 연 `tailscaled` 소켓에는 `→ serve` 뒤로 넘기는 곳이 나옵니다(`tailscaled (2661211) → serve http://127.0.0.1:8080`). 그 트래픽을 받는 소켓에는 `← tailnet` 뒤로 Tailscale 쪽 포트가 나옵니다(`web (812) ← tailnet :443`). 그래서 tailnet에서 닿는 loopback 서비스가 혼자만 쓰는 포트처럼 보이지 않습니다. Funnel로 인터넷에 연 포트는 `serve`나 `tailnet` 대신 `funnel`로 적습니다. 브라우저에서 Enter를 누르면 포트마다 종류와 넘기는 곳을 보여 줍니다. macOS의 Tailscale 앱은 자기 소켓을 목록에 드러내지 않으므로, 받는 소켓에만 표시가 붙습니다. Tailscale Services(`svc:`)는 읽지 않습니다. 설정을 읽지 못하면 행에 표시가 없고, `--json`의 `tailscale_serve_error`에 이유가 남습니다.
