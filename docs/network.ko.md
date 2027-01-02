[English](network.md) | **한국어** · [README로 돌아가기](../README.ko.md)

# 네트워크 점검

[네트워크 점검](#네트워크-점검) · [어디에 있는가](#어디에-있는가) · [Probe 임계값](#probe-임계값) · [Probe 진행 줄](#probe-진행-줄) · [빠진 인자](#빠진-인자) · [Doctor 실시간 화면](#doctor-실시간-화면) · [네트워크 품질](#네트워크-품질)

## 네트워크 점검

필요한 계층을 개별 점검하거나, `doctor`로 종합 진단합니다.

```bash
edc dns lookup example.com
edc tcp check example.com:443
edc tls check --min-days 14 example.com:443
edc http check --expect-status 200 https://example.com
edc net route example.com
edc doctor https://example.com
```

redaction을 적용한 report를 저장하고 나중에 열어 봅니다.

```bash
edc doctor --redact --json report.json https://example.com
edc report show report.json
edc report diff before.json after.json
```

`report diff`는 저장한 report 두 개를 비교하며, 악화된 probe가 있으면 exit code `1`을 반환합니다.

공통 option은 `--timeout`, `--json <path|->`, `--verbose`, `--redact`입니다. Go `flag` 규칙에 따라 option은 target 앞에 둡니다. 단위 없는 시간 값은 초로 읽으므로 `--timeout 5`는 `5s`입니다.

### 이름 조회

![edc dns lookup example.com이 주소 목록을, edc dns config가 resolver 설정을 각각 PASS로 출력하는 화면](media/dns.gif)

기본적으로 터미널과 JSON에 실제 IP 주소를 보여줍니다. `--redact`를 주면 `<ip:...>`로 가립니다.

한 번의 실행 안에서 같은 주소는 같은 token이 됩니다. 다만 `2001:db8::1:443`처럼 이름표나 포트가 붙은 글자도 올바른 주소이면, 둘을 함께 가려 다른 token이 됩니다. `src:2001:db8::1`처럼 16진수 글자로 끝나는 낱말 뒤에 주소가 오면, 낱말의 그 끝부분을 주소의 token 앞에 별도의 token으로 가립니다. token은 실행마다 새로 만든 임의의 키로 계산하므로 token에서 주소를 계산해 낼 수 없고, 서로 다른 실행의 token은 일치하지 않습니다. `redaction.key_id`가 같은 report끼리는 token을 비교할 수 있습니다. 비교할 수 없는 두 report를 주면 `edc report diff`가 알려 줍니다.

`edc dns lookup`은 시스템 답을 읽습니다. 그 답에 IPv4나 IPv6 주소가 없으면 이 host에 설정된 DNS 서버(macOS는 `scutil --dns`, Linux는 `/etc/resolv.conf`)에도 물어 빠진 주소를 더합니다. IPv4가 빠졌으면 WARN입니다. 이 host의 프로그램은 시스템 답을 쓰므로 접속에 실패할 수 있기 때문입니다. JSON에서는 전체 주소가 `addresses`에, 시스템 답이 `system_addresses`에 있습니다. 더한 주소에는 답한 DNS 서버를 함께 적습니다. `/etc/hosts`나 사내 DNS 영역에 있는 이름이면 그 서버가 다른 host의 주소를 답할 수 있습니다. 점이 없는 이름, `.local` 이름, IP 주소는 시스템 답만 씁니다. 터미널이 좁아 결과 줄이 잘리면 그 아래 표에 모든 주소를 보여 줍니다.

시스템 답 대신 DNS 서버 하나에 직접 물으려면 `edc dns lookup --resolver 8.8.8.8 example.com`을 씁니다. host의 DNS 설정은 바꾸지 않습니다.

`edc dns compare example.com`은 system resolver와 `1.1.1.1`을 비교합니다. 다른 DNS 서버를 쓰려면 `--resolver IP[:port]`를 반복해서 지정합니다. A, AAAA, CNAME, 응답 상태를 비교하고, 답을 레코드 종류별로 묶어 모두 같은 답은 한 번만 적습니다. 직접 지정한 resolver의 TTL도 보여 주되 TTL 차이만으로 불일치 처리하지는 않습니다. 응답이 다르면 WARN, system 조회가 실패하면 FAIL입니다.

### 연결 확인

![edc tcp check가 example.com:443 연결에 성공하고, 닫힌 port에서는 timeout phase와 함께 FAIL을 출력하는 화면](media/tcp.gif)

실패한 probe는 phase와 cause를 ERROR 블록으로 보여 주고 exit code `1`을 돌려줍니다.

handshake 뒤에 edc는 데이터를 보내지 않고 최대 300ms를 기다립니다. 그 안에 상대가 아무것도 보내지 않고 연결을 닫으면(FIN 또는 RST) `closed_early`로 실패합니다. 투명 proxy, VPN, SSH redirector는 어느 port든 handshake를 대신 받고, 자기 뒤쪽 connect가 실패하면 그제야 연결을 닫습니다. 그래서 handshake만으로는 port가 열렸다고 할 수 없습니다. SSH처럼 먼저 말하는 서버나 조용히 기다리는 서버는 통과합니다. SYN을 버리는 port 앞처럼 proxy가 300ms보다 늦게 포기하면 여전히 통과합니다. `--timeout`은 connect를 제한하고 300ms 관찰은 항상 끝까지 하므로, 확인이 `--timeout`보다 최대 300ms 길어질 수 있습니다. `-w`는 이렇게 닫힌 연결을 아직 준비되지 않은 것으로 보고 계속 기다립니다. 관찰 도중 `-w` 제한이 끝나면 그 시도는 연결로 치지 않습니다. `edc doctor`와 `edc tcp scan`은 이 확인을 하지 않습니다.

서버가 뜨는 동안처럼 포트가 연결을 받을 때까지 기다리려면 `-w`를 씁니다:

```bash
edc tcp check -w 10.0.0.9:5432      # 연결될 때까지 기다림, Ctrl-C로 멈춤
edc tcp check -w=5m 10.0.0.9:5432   # 5분 뒤 멈춤
```

`-w`는 1초마다 다시 시도하고, 시도 한 번은 `--timeout`(기본 3s)까지만 기다립니다. 그래서 SYN을 버리는 대상도 15초에 한 번이 아니라 3초마다 시도합니다. 터미널에서는 한 줄에 기다린 시간, 시도 번호, 마지막 원인을 고쳐 씁니다. pipe나 `--json`에서는 원인이 바뀔 때만 stderr에 한 줄 씁니다. 끝나면 마지막 시도를 보통 check처럼 출력하고, 기다린 시간과 시도 번호를 붙입니다. 종료 코드는 연결되면 `0`, 시간이 지나면 `1`, Ctrl-C면 `4`입니다. 시간 제한은 `=`로 붙여 씁니다. `-w 5m`으로 띄어 쓰면 `5m`이 두 번째 대상으로 읽히므로 edc가 `-w=5m`로 쓰라고 알립니다. `edc alias`는 `edc tcp check -w`를 `etw`로 줄여 줍니다.

`ping`처럼 port를 계속 지켜보려면 `-i`를 씁니다:

```bash
edc tcp check -i 1 10.0.0.9:80          # Ctrl-C를 누를 때까지 1초마다 연결
edc tcp check -i 1 -c 60 -t 2 10.0.0.9:80   # 60번 시도, 시도마다 2초 제한
```

`-i`, `-c`, `-t`는 `--interval`, `--count`, `--timeout`의 짧은 이름입니다. 단위 없는 숫자는 초로 읽으므로 `-i 1`은 1초입니다. `-c` 없이 `-i`만 주면 Ctrl-C를 누를 때까지 연결합니다. 그때 edc는 판정을 출력하고, 종료 코드는 `4`가 아니라 판정에 따릅니다. `--diagnose`, `--peer`, `--json`은 `-c`가 없으면 5번 시도하므로 실행이 항상 끝납니다. `-i`와 `-c`는 check를 다음 절의 `--diagnose`로 실행합니다. `-c`가 없는 실행은 시도마다 한 줄을 출력하고 live 화면을 쓰지 않습니다.

`tcp check`는 연결한 뒤 그 port의 프로토콜도 판별해 probe 이름 다음 열에 보여 줍니다.

```text
PASS  tcp.check goloop-p2p      10.0.0.9:7100 connected (38ms), peer 10.0.0.9
```

상세 내용은 `-v`로 봅니다.

```bash
edc tcp check -v 10.0.0.9:7100
```

```text
PASS  tcp.check goloop-p2p      10.0.0.9:7100 connected (38ms)
      protocol detail:
        peer           10.0.0.9
        node           hx0123456789abcdef0123456789abcdef01234567
        secure suites  none, tls, ecdhe
        aead suites    chacha, aes128, aes256
        basis          goloop SecureResponse
```

`-v`를 쓰면 연결 IP가 결과 줄에서 빠지고 판별 내용, 판별 근거와 함께 그 아래에 보입니다. 프로토콜 판별을 건너뛰려면 `--identify=false`를 붙입니다.

프로토콜은 port 번호가 아니라 응답으로 판별하므로, 서비스가 흔하지 않은 port에 있어도 찾습니다. 판별할 때는 단계마다 새로 연결하고, 처음 맞는 단계에서 멈춥니다.

1. 아무것도 보내지 않고 500ms 동안 읽습니다. 서버가 먼저 보내는 첫 바이트로 SSH, SMTP, FTP, POP3, IMAP, VNC, MySQL, NATS를 찾습니다. grpc-go 같은 평문 HTTP/2 서버는 `SETTINGS` frame을 먼저 보내므로, 그때는 바로 HTTP/2 단계로 넘어갑니다.
2. Redis `PING`을 보냅니다. Redis는 `+PONG`으로 답하고, 비밀번호가 걸려 있으면 `-NOAUTH` 같은 오류로 답합니다.
3. Memcached의 `version` 명령을 보냅니다.
4. PostgreSQL의 `SSLRequest`를 보냅니다. PostgreSQL과 PgBouncer는 `S`나 `N` 한 바이트로 답합니다.
5. TLS handshake를 시도하고, 성공하면 TLS 안쪽 프로토콜을 찾습니다.
   - ALPN이 `h2`면 gRPC health check 요청을 하나 보냅니다. gRPC 서버는 `grpc-status`로 답하고, 그 밖의 서버는 `https`로 나옵니다. 이 요청은 대상 서버의 access log에 `POST`로 남습니다.
   - ALPN이 `http/1.1`이면 `GET /`을 보내고 `https`로 보여 줍니다.
   - ALPN이 없으면 300ms 동안 인사말(`imaps`, `pop3s`, `smtps`)을 기다린 뒤 Redis `PING`을 보냅니다. Redis 서버는 `rediss`로 나오고, HTTPS 서버는 `400`으로 답해 `https`로 나옵니다. 둘 다 아니면 새 연결로 `GET /`을 보냅니다. 맞는 것이 없으면 `tls`로 나옵니다.
   - 여기서는 인증서를 검증하지 않으므로 검증은 `edc tls check`로 합니다.
6. MongoDB의 `hello` 명령을 보냅니다.
7. `Host:` header 없이 `GET / HTTP/1.0`을 보냅니다. 상태 줄과 `Server` header를 보여 주고, 서버가 `X-ClickHouse-` header를 보내면 `ClickHouse`도 보여 줍니다. 서버가 아무것도 보내지 않고 기다리면 `Host:` header를 넣어 다시 보냅니다. port가 HTTP port면 처음부터 `Host:` header를 넣습니다. ClickHouse의 native port는 이 요청에 `Port 9000 is for clickhouse-client program`으로 답하므로 `clickhouse`로 나옵니다. HTTPS 서버도 평문 HTTP에 400으로 답합니다. 그래서 상태가 400이고 TLS가 아닌지 아직 확인하지 못했으면, `http`로 보여 주기 전에 TLS를 한 번 더 시도하고 최대 1초를 기다립니다.
8. goloop P2P 인증의 첫 packet을 보냅니다. goloop 노드는 자기 노드 주소를 담아 답합니다. 이어서 두 번 더 물어 노드가 받는 보안 방식(`none`, `tls`, `ecdhe`)과 암호 방식(`chacha`, `aes128`, `aes256`)을 `-v`에서 보여 줍니다. 서명하지 않으므로 노드에 peer로 참가하지 않고, 노드의 role은 알 수 없습니다. goloop 노드는 한 주소에서 오는 새 연결을 초마다 제한하므로, 노드가 답 없이 연결을 끊으면 1초 간격으로 최대 두 번 더 시도하고 `--json`에 `protocol_retried`를 남깁니다.
9. TLS 없이 HTTP/2 connection preface(h2c)를 보낸 뒤 gRPC health check 요청을 하나 보냅니다. 평문 gRPC 서버는 `grpc`로, 그 밖의 HTTP/2 서버는 `h2c`로 나옵니다.
10. AMQP 0-9-1 protocol header를 보냅니다. broker는 `Connection.Start`로 답하고, 결과에 제품과 버전(예: `RabbitMQ 4.4.1`)이 나옵니다. 자기 protocol header를 돌려보내는 broker는 제시한 버전이 나옵니다.
11. Kafka `ApiVersions` 요청을 보냅니다. broker는 로그인 전에 답합니다.
12. 사용자 이름 없이, 새 client ID(예: `edc-3db18691`)로 MQTT `CONNECT`를 보냅니다. 결과에 `CONNACK` 코드(예: `accepted`, `not authorized`)가 나옵니다. broker가 받아들이면 client session이 열리므로 바로 `DISCONNECT`를 보냅니다.
13. Cassandra `OPTIONS` 요청을 보냅니다. 결과에 CQL 버전이 나옵니다. ScyllaDB도 같은 요청에 답합니다.

이 순서는 탐침이 다른 서비스를 건드리지 않게 정했습니다. Redis는 HTTP `Host:` header를 받으면 `Possible SECURITY ATTACK detected`를 log에 남깁니다. 그래서 Redis `PING`을 HTTP 요청보다 먼저 보내고, 첫 HTTP 요청에는 `Host:` header를 넣지 않습니다. Redis 단계가 Redis를 놓쳐도, Redis는 HTTP 요청에 `GET` 명령 오류로 답하므로 그 오류로 Redis를 찾습니다. 서버가 먼저 말하는 서비스는 탐침을 받아도 인사말을 보내므로, 그 인사말로 찾습니다. goloop 뒤의 단계는 30바이트보다 짧게 보내고, goloop 노드는 30바이트를 기다립니다. 그래서 흔하지 않은 port의 goloop 노드를 멈추지 않도록 이 단계들을 goloop 뒤에 둡니다. Kafka는 Cassandra 요청의 앞 4바이트를 약 64MB의 길이로 읽으므로, Cassandra 단계는 Kafka 단계 뒤에 둡니다.

port가 어떤 단계의 흔한 port면 그 단계를 먼저 하고, 인사말을 기다리지 않습니다. 예를 들어 6379는 Redis, 5432는 PostgreSQL, 27017은 MongoDB, 443은 TLS, 80·8080·8123·9000은 HTTP, 7100은 goloop, 50051은 h2c, 5672는 AMQP, 9092는 Kafka, 1883은 MQTT, 9042는 Cassandra부터 시작합니다. port는 순서만 정합니다. 6379에서 SSH가 돌고 있으면 결과는 `ssh`입니다.

port가 가리킨 단계는 최대 1초를 기다립니다. 나머지 단계는 연결 시간으로 정한 200ms에서 1초 사이를 기다리고, HTTP 단계는 최소 500ms를 기다립니다. 한 host에서 흔한 port에 있는 서비스는 약 50ms에 판별했습니다. 같은 서비스를 흔하지 않은 port로 옮기면 Redis, PostgreSQL, Memcached, nginx, RabbitMQ, MQTT, Cassandra는 약 0.55초, ClickHouse native port는 0.75초, Kafka는 0.96초, ClickHouse HTTP 인터페이스는 1.16초, MongoDB와 goloop는 약 1.2초가 걸렸습니다. 판별은 전체 3초에서 멈춥니다. 연결만 받고 아무 답도 하지 않는 서버는 이 상한에 걸립니다. 그때 결과는 `unknown`이고, `-v`에 `stopped`가 나오며, `--json`에 `protocol_timed_out`이 추가됩니다. 어떤 탐침에도 답이 없었다면 `-v`에 `replies`가 나오고 `--json`에 `protocol_no_reply`가 추가됩니다. 시간을 늘려 달라질 수 있으면 `next` 줄에 `--identify=10s`를 붙인 명령을 보여 줍니다. `--identify=10s`처럼 시간을 주면 그 시간에서 멈추고 단계마다 1초씩 기다리므로, 느리게 답하는 서버도 찾습니다. 서버가 edc가 모르는 바이트를 보냈다면 시간을 늘려도 결과가 같으므로 `unknown`만 보이고 `next` 줄은 없습니다. 맞는 단계가 없으면 `unknown`을 보여 주고, 서버가 바이트를 보냈다면 `-v`에서 그 앞부분을 보여 줍니다. 판별 결과는 상태와 종료 코드를 바꾸지 않습니다. 대상에는 로그인 전에 끝나는 짧은 연결이 남고, 대상의 log에 오류로 기록될 수 있습니다. 예를 들어 흔하지 않은 port의 PostgreSQL은 `invalid length of startup packet`을 남기고, HTTP 서버는 탐침마다 상태 400 요청으로 기록합니다. 흔하지 않은 port에서는 앞 단계의 탐침 때문에 RabbitMQ가 `client did not start with AMQP protocol header`, Kafka가 `InvalidReceiveException`, Cassandra가 `Protocol exception`, Mosquitto가 `protocol error`를 남깁니다. 흔한 port에서도 RabbitMQ는 `client unexpectedly closed TCP connection`을 남깁니다. 이것이 문제가 되면 `--identify=false`를 붙입니다. `--json`에는 `protocol`, `protocol_detail`, `protocol_basis` metric이 추가됩니다. goloop이면 `goloop_node`, `goloop_secure_suites`, `goloop_aead_suites`도 추가되고, 응답을 받지 못한 항목이 있으면 `goloop_unchecked`가 추가됩니다. `-w`와 `--diagnose`는 프로토콜을 판별하지 않고 `--identify`도 받지 않습니다. `edc doctor`도 프로토콜을 판별하지 않습니다.

`--debug`(또는 `-vv`)를 붙이면 무슨 일이 있었는지 단계별로 보여 줍니다.

```text
$ edc tcp check --debug 127.0.0.1:5672
PASS  tcp.check amqp            127.0.0.1:5672 connected (0s), peer 127.0.0.1
      debug:
         +0.0ms  connect     127.0.0.1:59434 → 127.0.0.1:5672 · 0.3ms
                 tcp         rtt 0.1ms · rto 201ms · mss 32741 · SACK on · timestamps on · window scale on · ECN off · retransmits 0
                 identify    port 5672 points to amqp: send it first, no banner wait
         +2.8ms  amqp        matched amqp · 1.9ms
                               → protocol header AMQP 0-9-1 · 8 B
                               ← Connection.Start · AMQP 0-9 · 556 B in 1.1ms
                                 product RabbitMQ · version 4.4.1 · platform Erlang/OTP 29.1.3 · cluster_name rabbit@5d4470206a51
                                 mechanisms PLAIN AMQPLAIN ANONYMOUS · locales en_US
```

각 줄의 뜻은 다음과 같습니다.

- `dns`: 이름의 주소 목록입니다. 연결은 Go 안에서 이름을 조회하므로, 이 줄을 위해 한 번 더 조회합니다.
- `connect`: 출발·도착 주소와 연결 시간입니다.
- `tcp`: handshake에서 커널이 합의한 값입니다. RTT, RTO, MSS, SACK, timestamp, window scale, ECN, 재전송 수를 보여 줍니다. Linux에서는 window scale을 `on`·`off`로만 보여 줍니다. 연결이 900ms 이상 걸리면 SYN 재전송이 있었을 가능성이 크다는 줄이 붙는데, 이것은 시간만 보고 추정한 것입니다.
- 판별 단계마다 한 줄: 맞은 단계는 펼쳐서 보낸 것(`→`)과 받은 것(`←`)을 프로토콜의 말로 풀어 보여 줍니다. 나머지 단계는 보낸 것과 서버의 반응(`waited`, `closed by the server`, `reset by the server`, 맞지 않은 응답)을 한 줄로 보여 줍니다.
- goloop 노드에는 연결이 세 번 열립니다. 암호 방식(secure suite) 후보마다 하나씩입니다. edc는 packet 모양을 한 번만 보여 주고, 연결마다 edc가 제안한 방식과 노드가 고른 방식을 한 줄씩 보여 줍니다. `--debug=raw`는 연결마다 모두 보여 줍니다.
- `stopped`: 시간 상한 때문에 보내지 못한 단계입니다.
- `result`: 결과가 그렇게 나온 이유입니다. 프로토콜이 `unknown`이거나 단계를 둘 이상 시도했을 때만 나옵니다. 맞은 단계가 하나뿐이면 그 단계 줄이 이미 같은 말을 합니다.

색을 쓰는 터미널에서는 맞은 단계가 굵은 초록, `→`가 파랑, `←`가 초록으로 보입니다. 맞지 않은 단계는 회색이고, 서버가 끊거나 거부한 연결은 노랑입니다. 색이 없어도 글의 뜻은 같습니다.

root 권한 없이는 SYN·SYN-ACK 패킷 자체를 볼 수 없습니다. `tcp` 줄은 handshake에서 합의한 결과를 보여 줍니다. 패킷을 보려면 Linux에서 root로 `edc tcp check --diagnose`를 씁니다.

TLS 안쪽은 record가 암호화돼 있으므로, TLS 버전·cipher·ALPN·인증서를 보여 준 뒤 TLS 안쪽의 평문 교환을 보여 줍니다. 여기서는 인증서를 검증하지 않습니다. `Set-Cookie`, 인증 header, MySQL salt처럼 서버가 보낸 민감한 값은 숨깁니다. `--redact`는 이 줄들의 주소도 가립니다.

`--debug=raw`(또는 `-vvv`)는 탐침마다 바이트를 방향별로 256바이트까지 hex로 보여 줍니다. goloop, MongoDB, AMQP, Cassandra는 `header`, `payload (msgpack)`, `footer`처럼 구간을 나눠 보여 줍니다. `--json`에는 이 줄들이 `debug`로 들어갑니다.

`edc watch http -i 0.1 https://example.com`은 Ctrl-C까지 페이지를 반복 확인합니다. `-i`는 초 단위 소수(최소 `0.1`)나 `100ms` 같은 duration을 받으며, `--duration 1m`으로 종료 시각을 정할 수 있습니다. 매 sample에 HTTP status, 읽은 body byte(최대 10 MiB), 소요 시간과 수집된 DNS/TCP/TLS/TTFB 시간을 표시합니다. DNS의 IP 집합이 바뀌면 새 목록을 보여 줍니다. 완료한 표본이 있으면 마지막에 min/avg/p95/max 지연과 최장 연속 실패 시간을 요약합니다. `--json <path|->`는 마지막 요약을 포함한 JSON Lines를 출력합니다. 요약에는 `observation_status`(`observed` 또는 `no_samples`)와 `stop_reason`(`duration` 또는 `cancelled`)이 추가됩니다.

완료한 표본이 없으면 텍스트 요약은 관측 종료 이유를 설명하고 지연 통계를 생략합니다. 이때 대상의 상태를 판단할 수 없습니다. 완료한 표본 없이 관측 시간이 끝나면 exit code는 `2`, 취소하면 `4`입니다. 완료한 표본이 있으면 기존 정책을 유지합니다. 실패한 표본이 있으면 `1`, 없으면 취소한 경우에도 `0`입니다.

`edc listen --watch`는 현재 listener를 한 번 출력한 뒤 socket의 생성·종료·소유 process 변경을 알려 줍니다. 변경 줄은 터미널에서 반전 표시합니다. 같은 interval·duration 옵션을 받으며, `--json`은 초기 snapshot·event·요약을 JSON Lines로 출력합니다.

기본·상세 표의 범위 열과 watch 변경 줄은 소켓이 바인딩한 주소를 loopback, 모든 인터페이스, 특정 주소, Unix, 알 수 없음으로 구분합니다.

wildcard의 모든 인터페이스는 관측한 주소 계열의 바인딩을 뜻합니다. 외부 접근 가능 여부, 방화벽 규칙, IPv6 dual-stack 동작을 판단하는 값은 아닙니다.

### Port scan

`edc tcp scan`은 host 하나의 여러 port에 연결해 어느 port가 응답하는지 보여 줍니다.

```bash
edc tcp scan example.com
edc tcp scan --ports 22,80,443,8000-8100 example.com
edc tcp scan --ports 1-1024 --parallel 64 --timeout 2m 10.0.0.5
```

대상은 port 없는 host입니다. `--ports`에는 port 번호와 범위를 쉼표로 구분해 적습니다. `--ports`가 없으면 `edc audit`이 지켜보는 민감 port와 원격 접속·웹·메일에 흔히 쓰는 port를 확인합니다. 이름은 한 번만 풀고 IPv4 주소를 우선해 그 주소로만 연결하며, 요약에 그 주소를 적습니다.

port마다 TCP connect를 한 번 하고 2초까지 기다립니다. 결과는 port마다 다음 중 하나입니다.

| 상태 | edc가 본 것 |
| --- | --- |
| `열림` | handshake가 끝남 |
| `거부` | host가 RST로 답함. host는 살아 있고 그 port에서 듣는 것이 없음 |
| `응답 없음` | 2초 안에 답이 없음. 방화벽이 SYN을 버렸거나, host가 닫힌 port에 RST를 보내지 않음 |
| `오류` | 응답을 받기 전에 connect가 실패함. 예: `no route to host` |
| `미확인` | `--timeout`이 먼저 끝나 확인하지 못함 |

`응답 없음`은 닫힘과 같지 않습니다. edc는 조용한 방화벽과 닫힌 port를 추측으로 가르지 않습니다.

`--parallel`은 동시에 여는 연결 수이며 기본 32, 최대 256입니다. `--timeout`은 scan 전체의 예산이며 기본 60초입니다. 예산이 먼저 끝나면 결과는 WARN이 되고, evidence에 확인하지 못한 port를 적고, warning에서 `--timeout`이나 `--parallel`을 올리라고 알립니다. 65535개 port를 모두 보려면 기본값보다 큰 예산이 필요합니다.

handshake나 RST로 답한 port가 하나라도 있으면 PASS입니다. 아무 port도 답하지 않으면 WARN이고, `next` 줄에 그 중 한 port를 넣은 `edc tcp check --diagnose`를 보여 줍니다. 이름을 풀지 못하거나 모든 connect가 응답 전에 실패하면 FAIL입니다. port 목록은 `-v` 없이도 보입니다. `--json`은 `ports` metric에 모든 port의 상태와 연결 시간을 남깁니다. JSON의 상태 이름은 영어에 밑줄을 쓴 `open`, `refused`, `no_reply`, `error`, `not_scanned`입니다.

edc는 port마다 TCP connect 하나를 열고 데이터는 보내지 않습니다. 직접 운영하거나 점검 허가를 받은 host만 scan하세요.

### 두 host 사이의 끊긴 구간 찾기

tunnel이나 firewall 너머로 TCP 연결이 안 될 때는 명령 두 개를 같이 실행합니다. client host에서 `edc tcp check --diagnose`를, 대상 host에서 같은 시간에 `edc tcp expect`를 실행합니다. 앞의 명령은 client에서 무엇이 나갔는지, 뒤의 명령은 대상에 무엇이 도착했고 대상이 어떻게 답했는지 보여 줍니다. 둘을 합치면 어느 구간이 packet을 버리는지 드러납니다.

| client 판정 | 대상 판정 | 먼저 의심할 곳 |
|---|---|---|
| `no_reply` | `no_syn` | 두 host 사이의 경로: tunnel selector, firewall 정책, NAT |
| `no_reply` | `synack_no_ack` | 돌아오는 경로: 역방향 route, 역방향 selector, client 쪽 rp_filter |
| `no_reply` | `syn_no_reply` 또는 `dropped_unseen` | 대상 host: host firewall, rp_filter, 가득 찬 listen queue |
| `refused` | `rst` | 대상 host: listener가 없거나 host firewall이 port를 거부 |
| `closed_early` | `completed` | 대상 host: 서비스나 그 접근 규칙이 연결을 끊음 |
| `closed_early` | `rst` | 대상 host가 이 client 출발지를 거부함. 경로 위의 proxy가 handshake를 대신 받고 RST를 가림 |
| `closed_early` | `no_syn` | 두 host 사이의 경로: proxy나 redirector가 대상 대신 답함 |
| `local_drop` | 무엇이든 | client host: 자기 firewall |
| `degraded` | `completed` | 경로 품질: `edc net mtu`로 확인 |
| `connected` | `completed` | 경로는 동작합니다. 다음은 TLS와 애플리케이션입니다 |

`closed_early`일 때는 다른 출발지의 결과를 쓰지 않습니다. 대상이 client 출발지를 보지 못했다면, 다른 출발지가 완료됐든 RST를 받았든 `report join`은 구간을 정하지 않습니다. 그 handshake는 다른 client나 proxy의 것일 수 있고, host firewall은 출발지마다 다르게 거부할 수 있습니다. 대상이 이 client를 보는 주소를 `--from`으로 주고 `tcp expect`를 다시 실행합니다.

두 결과를 `--json`으로 저장해 네트워크 장비 담당자에게 넘기면, 장비 설정 전체 대신 판정된 구간의 policy, selector, NAT 규칙만 보면 됩니다.

### 두 report 합치기

`edc report join`은 저장한 두 report를 읽어 구간을 이름 짓습니다. 두 파일의 순서는 상관없습니다.

```bash
edc report join [--json <path|->] [--redact] client.json target.json
```

두 report는 `--redact` 없이 저장하고, 출력에서 주소를 가리려면 `report join`에 `--redact`를 주세요. 한쪽만 가렸거나 서로 다른 실행에서 가린 report는 거부하고 종료 코드 2로 끝납니다.

client의 출발지 주소를 대상 report의 `sources`와 맞춘 뒤 위 표를 두 판정에 적용하고, 실제 주소를 채운 장비 담당자용 확인 목록을 출력합니다.

| 구간 | 뜻 | status |
|---|---|---|
| `between_hosts` | 두 host 사이의 경로가 SYN을 버립니다 | fail |
| `return_path` | 대상의 응답이 돌아오지 않습니다. `no_reply`와 `rst`의 조합도 여기에 듭니다 | fail |
| `target_host` | 대상 host가 잘못 답하거나 답하지 않습니다 | fail |
| `client_host` | client host가 자기 packet을 버립니다 | fail |
| `path_quality` | 경로는 동작하지만 packet을 잃습니다. `intermittent`와 `completed`의 조합도 여기에 듭니다 | warn |
| `works` | 경로가 동작합니다 | pass |
| `inconsistent` | 두 report가 같은 흐름을 담고 있지 않습니다 | warn |
| `undetermined` | 구간을 정하지 못했습니다. `reply_hidden_ipsec`, `dns_failed` 등이 해당합니다 | warn |

`refused`와 `no_syn`의 조합은 경로 위의 장비가 RST를 보낸 것이므로 `between_hosts`입니다.

다음 세 경우에는 경고를 붙이고 판정이 약해집니다: client와 대상의 port가 다를 때, client 출발지가 대상의 출발지 목록에 없거나 `--from`이 걸러 냈을 때, 두 실행의 시간이 겹치지 않을 때. 출력에는 두 report의 시작 시각 차이가 보입니다.

client report의 `basis`가 `phases`면 client host 자신의 drop을 배제하지 못하므로 그 사실을 함께 알립니다.

`--json`은 `inputs`, `segment`, `status`, `summary`, `warnings`, `checklist`, `client`, `target`, `time`을 담은 객체 하나를 씁니다. `--redact`는 주소와 host 이름을 가립니다. exit code는 경로가 동작하면 `0`, 다른 구간이면 `1`, usage 오류나 edc report가 아닌 파일이면 `2`입니다.

join JSON의 `target`에는 대상 report의 `listener`가 들어갑니다. 대상이 `--listen`으로 실행했으면 구간 판정은 그대로이고, 서비스 자체는 시험하지 않았다는 경고가 붙습니다.

### client에서 양쪽 함께 실행

`--peer`를 주면 대상 host의 `edc tcp expect`를 ssh로 함께 실행합니다. client에서 명령 하나로 두 명령과 join까지 마칩니다.

```bash
edc tcp check --diagnose --peer <ssh-host> [--count N] [--interval 1s] [--timeout 5s] [--json <path|->] [--redact] <host:port>
```

`--peer`를 주면 `--diagnose`로 실행합니다. ssh 접속 대상에는 OpenSSH 설정의 별칭이나 `user@host`를 씁니다. 이 값은 `<host:port>`와 달라도 됩니다. 예를 들어 ssh는 bastion 별칭으로 접속하고 대상은 사설 IP로 줄 수 있습니다.

peer host는 다음 조건을 갖춰야 합니다.

- Linux이고, 로그인 shell의 PATH에 edc 0.80.0 이상이 있습니다.
- ssh 사용자가 root이거나, 그 사용자가 `sudo -n`으로 edc를 실행할 수 있습니다.
- 로컬 ssh agent와 known hosts로 묻지 않고 접속할 수 있습니다.

조건이 맞지 않으면 첫 연결 전에 멈추고 고칠 방법을 알려 줍니다. exit code는 `2`입니다.

명령은 다음 순서로 동작합니다.

1. peer의 edc version과 사용자 ID를 확인합니다.
2. peer에서 `edc tcp expect --json - --duration <D> <port>`를 시작합니다. `--from`에는 이 host의 출발지 주소를 줍니다. 대상 주소가 공인 주소이고 출발지 주소가 사설 주소면 NAT가 출발지를 바꾸므로 `--from`을 주지 않습니다.
3. peer가 capture를 시작할 때까지 기다린 뒤 대상에 `--count`번 연결합니다.
4. 시도 줄 사이에 peer의 줄을 `[<ssh-host>]`를 붙여 보여 줍니다.
5. peer를 멈추고 그 report를 받아 두 report를 합칩니다.

출력에는 client 결과, peer 결과, join 판정과 장비 담당자가 볼 항목이 나옵니다. 경로가 정상이면 exit code는 `0`이고, 그 밖의 판정이면 `1`입니다. Ctrl-C를 누르면 시도를 멈추고 peer도 멈춘 뒤 그때까지의 결과를 보여 주고 `4`로 끝납니다. ssh 연결이 끊어지면 peer의 process도 스스로 멈춥니다. 이마저 실패할 때를 대비해 `--duration`으로 실행 시간을 제한합니다.

`--json client.json`은 `client.json`, `client.target.json`, `client.join.json` 세 파일을 씁니다. `--json -`은 `client`, `target`, `join`을 담은 객체 하나를 stdout에 쓰고, 실시간 줄은 stderr로 보냅니다. `--redact`는 파일과 실시간 줄의 주소와 host 이름을 가립니다.

### TCP 경로 진단

연결을 여러 번 시도하고 의심 구간을 판정합니다.

```bash
edc tcp check --diagnose example.internal:443
sudo edc tcp check --diagnose --count 10 --interval 2s --timeout 5s 10.0.0.9:5432
```

먼저 경로(interface, gateway, source 주소)를 보여 주고, 연결을 `--count`번(기본 5, `--diagnose -i`에 `-c`가 없어도 5) 시도하며 시도마다 한 줄을 출력합니다. `--timeout`은 시도 하나의 connect 제한입니다. 연결되면 한 번 확인할 때처럼 상대가 닫는지 최대 300ms 지켜봅니다. `--interval`은 시도가 끝난 뒤 기다리는 시간(기본 1s)이고, 이 300ms를 포함합니다. 전체 시간은 count×(timeout+300ms)에 간격과 추적 시작 시간(약 2초)을 더한 값을 넘지 않습니다. 추적할 때는 시도마다 300ms가 더 붙습니다.

Linux에서 root로 실행하면 이 흐름의 TCP 이벤트와 kernel drop을 함께 추적합니다. 시도마다 SYN 재전송, RST, RTT, drop을 세고, 추적 중에는 시도마다 300ms를 더 기다립니다. macOS이거나 root가 아니면 추적을 건너뛰고 연결 phase만으로 판정하며, 경고로 그 사실을 알립니다.

| 판정 | 뜻 | 다음 명령 |
|---|---|---|
| `local_drop` | 이 host가 이 흐름의 packet을 버렸습니다 | `sudo nft list ruleset` |
| `refused` | 바로 RST를 받았습니다 | 대상에서 `edc listen --tcp` |
| `no_reply` | SYN에 응답이 없고 이 host의 drop도 없습니다 | 대상에서 `edc tcp expect --from <source> <port>` |
| `closed_early` | handshake 뒤 300ms 안에 상대가 데이터 없이 연결을 닫았습니다. proxy, VPN, SSH redirector가 handshake를 대신 받았을 수 있습니다. 유지된 연결이 하나도 없으면 fail, 있으면 warn입니다 | 대상에서 `edc listen --tcp` |
| `intermittent` | 일부만 연결됐습니다 | 대상에서 `edc tcp expect --from <source> <port>` |
| `degraded` | 연결은 됐지만 재전송이 있거나 느립니다 | `edc net mtu <host>` |
| `connected` | 모두 정상으로 연결됐습니다. 다음은 TLS와 애플리케이션입니다 | 443 같은 TLS port는 `edc tls check <host:port>`, 80과 8080은 `edc http check http://<host:port>`, 그 밖의 port는 없음 |

경로 중간의 firewall도 RST를 보낼 수 있습니다. 판정에는 `NETFILTER_DROP`, `XFRM_POLICY`처럼 흐름을 막는 drop 이유만 쓰고, 나머지는 `other_drops`로 남깁니다.

`--json`은 `tcp.diagnose` 결과 하나를 씁니다. metrics에는 `attempts`, `totals`, `drops`, `trace`, `verdict`, `basis`가 있고, 추적하지 않은 값은 key가 빠집니다. 일찍 닫힌 시도에는 `closed_early`(`fin` 또는 `rst`)와 `closed_after_ms`가 붙고, `totals.closed_early`가 그 수를 셉니다.

network namespace에서 시험할 때는 `nsenter --net=/run/netns/<이름>`을 씁니다. `ip netns exec`를 쓰면 tracefs가 가려져 추적을 건너뜁니다.

### 대상 host에서 도착 확인

목적지 host에서 `edc tcp expect`를 실행하면 SYN이 이 host에 도착하는지, host가 어떻게 답하는지 보입니다.

```bash
sudo edc tcp expect [--from <ip|cidr>] [--duration 30s] [--until syn|handshake] [--stop-after N] [--listen] [--json <path|->] [--redact] [-v] <port>
```

- Linux에서만 실행하며 root나 `CAP_NET_RAW`가 필요합니다. 없으면 exit code `3`으로 멈춥니다.
- 모든 interface의 TCP header만 읽고 payload는 남기지 않습니다.
- `--duration`을 생략하면 Ctrl-C까지 기다립니다. 최대 1h입니다.
- `--from`은 주소 하나나 CIDR 대역에서 온 packet만 셉니다.

실행 중에는 `SYN in`, `SYN-ACK out`, `RST out`, `ESTABLISHED`, `DROP`, `ROUTE`를 한 줄씩 보입니다. packet 줄의 시각은 kernel이 packet을 받거나 보낸 시각입니다. edc는 줄을 100ms 동안 모았다가 시각순으로 보이므로, 같은 SYN의 `RST out`이 `DROP` 줄보다 먼저 나옵니다. 같은 연결 시도에서 SYN-ACK가 다시 나가면 재전송 번호가 붙고, 돌아가는 경로가 끊긴 신호입니다. 이 host가 연결 시도를 거부하면 `ROUTE` 줄 뒤에 `HINT` 줄이 붙어 이유와 drop 이유, client가 보는 오류를 알립니다. 출발지마다 한 번만 보이며, 아래 `rst` 이유와 같은 규칙을 쓰므로 drop 이유가 없으면 나오지 않습니다. 끝나면 출발지와 도착 interface별 표, 돌아가는 경로, 판정을 보입니다.

| 판정 | 뜻 | 상태 | exit code |
|---|---|---|---|
| `completed` | client가 마지막 ACK를 보냈습니다. 경로가 동작합니다. | pass | `0` |
| `rst` | host가 RST를 보냈습니다. 요약이 이유를 말합니다. 표 아래 목록을 참고하세요. | fail | `1` |
| `synack_no_ack` | SYN-ACK를 보냈지만 ACK가 돌아오지 않았습니다. 역방향 route와 역방향 IPsec selector를 확인하세요. | fail | `1` |
| `syn_no_reply` | SYN은 왔지만 host가 답하지 않았습니다. firewall, rp_filter, 가득 찬 listen queue 중 하나가 버립니다. | fail | `1` |
| `dropped_unseen` | packet socket에는 SYN이 보이지 않았지만 kernel이 그 port의 packet을 버렸습니다. | fail | `1` |
| `reply_hidden_ipsec` | 답이 IPsec policy를 타고 ESP로 나가 edc가 볼 수 없습니다. | warn | `1` |
| `no_syn` | SYN이 오지 않았습니다. | fail | 관측 시간이 끝나면 `2`, Ctrl-C면 `4` |

`rst` 판정이면 맨 앞에 보이는 출발지의 kernel drop 이유로 RST를 보낸 이유를 좁힙니다.

- `NETFILTER_DROP`: host firewall 규칙이 SYN을 거부했습니다. 다음 단계에 규칙을 보는 명령이 나옵니다.
- `NO_SOCKET`이고 port에 listener가 없으면: port에서 기다리는 process가 없습니다.
- `NO_SOCKET`이고 listener가 `127.0.0.1` 같은 다른 주소에만 묶여 있으면: 요약에 listener의 주소가 나옵니다. listener가 `docker-proxy`이면 다음 단계에 SYN이 온 주소를 넣은 `-p` 값이 나옵니다.
- 그 밖의 `NO_SOCKET`: kernel이 그 주소와 port를 받을 socket을 찾지 못했습니다.

drop 이유가 없으면 요약은 listener가 없는 경우와 host firewall이 거부하는 경우를 함께 말합니다. 출발지에 `NETFILTER_DROP`과 `NO_SOCKET`이 함께 있어도 두 경우를 함께 말합니다. 출발지의 drop 이유는 모든 시도를 합친 것이라 이 RST가 어느 쪽인지 알 수 없기 때문입니다. port에 listener가 있으면 다음 단계에 `--listen`을 넣지 않습니다. 이미 쓰는 port에서는 `--listen`이 exit code `2`로 멈추기 때문입니다.
metrics의 `rst_cause`는 `firewall`, `no_listener`, `loopback_only`, `other_address`, `no_socket` 중 하나입니다. 이유를 좁히지 못하면 `rst_cause`가 없습니다.

출발지가 여럿이면 모든 출발지가 한 번 이상 연결되어야 exit code가 `0`입니다.

돌아가는 경로는 `ip route get <출발지> from <SYN을 받은 주소>`와 같은 조회입니다. 나가는 interface가 도착 interface와 다르고 rp_filter가 `1`(strict)이면 kernel이 SYN을 버린다고 경고합니다. rp_filter는 도착 interface 값과 `all` 값 중 큰 값을 쓰며, IPv4에만 적용합니다.

eBPF와 `skb/kfree_skb` tracepoint를 쓸 수 있으면 `NO_SOCKET`, `IP_RPFILTER`, `NETFILTER_DROP` 같은 kernel drop 이유를 붙입니다. 쓸 수 없으면 이 부분만 `skip`과 이유를 보이고 관측은 계속합니다. `ip netns exec` 안에서는 tracefs가 없으므로 `nsenter --net`을 쓰세요.

이 host가 IPsec 종단이면 다음을 참고하세요.
- tunnel mode: 복호화한 SYN은 보이지만 SYN-ACK와 RST는 ESP로 나가 보이지 않습니다. edc는 client의 ACK와 drop 이유로 판정합니다.
- transport mode: 복호화한 SYN도 보이지 않습니다. edc는 drop 이유로 판정하고 경고를 보입니다. `ip -s xfrm state`의 counter를 확인하세요.

`--json`은 probe `tcp.expect` 하나를 담은 report를 씁니다. `--json -`이면 실시간 줄은 stderr로 갑니다. 저장한 파일은 `edc report show`로 다시 볼 수 있습니다.

한계: 마지막 ACK에 data를 실은 client의 handshake는 보지 못합니다. IPv6 확장 header와 IPv4의 두 번째 이후 fragment는 읽지 않습니다. 경로 조회는 fwmark와 UID 규칙을 재현하지 않습니다.

#### 시작, 멈춤, 다음 단계

시작할 때 이 port의 listener(process, PID, 주소)를 보입니다. 기다리는 process가 없으면 SYN이 RST를 받는다고 알립니다. listener가 loopback에만 묶여 있으면 다른 host의 SYN은 RST를 받으므로 경고합니다.

대기 줄에는 이 host의 실제 주소로 만든 client 명령이 나옵니다. `--from`이 있으면 그 주소로 돌아가는 경로의 출발 주소를 씁니다. `--from`이 없으면 carrier가 있는 interface의 IPv4 주소를 3개까지 보이며, 기본 경로 interface가 앞이고 container bridge는 뒤입니다.

- `--until syn`은 첫 SYN을 본 1초 뒤에 멈춥니다. 그래서 이 host의 답이 결과에 남습니다.
- `--until handshake`는 첫 handshake 완료에서 멈춥니다.
- `--stop-after N`은 N번째 연결 시도를 본 1초 뒤에 멈추며, 그 1초 사이의 시도도 셉니다.

일찍 멈춰도 정상 종료이고, 종료 코드는 판정이 정합니다. `stop_reason`은 `duration`, `cancelled`, `until_syn`, `until_handshake`, `stop_after` 중 하나입니다. `--until`이 `syn`이나 `handshake`가 아니거나 `--stop-after`가 1보다 작으면 종료 코드는 `2`입니다.

터미널에서는 맨 아래 상태 줄에 경과 시간, SYN, handshake, kernel drop, 다른 port의 SYN을 보이고, 결과를 쓰기 전에 지웁니다. `--json -`이거나 stdout이나 stderr가 터미널이 아니면 상태 줄을 그리지 않습니다.

다른 TCP port로 온 SYN은 두 번째 packet socket으로 port별 수만 셉니다. loopback, 이 host를 지나가기만 하는 packet, `--from` 밖의 출발지는 세지 않습니다. metrics의 `other_port_syns`에는 SYN이 많은 port 5개가 들어갑니다. 이 port로 온 SYN이 없으면 client가 다른 port를 쓰고 있을 수 있으므로 그 port들을 경고에 보입니다.

결과 뒤에는 판정별 다음 단계와, client report와 합치는 명령을 보입니다.

#### 서비스가 내려가 있을 때 경로만 시험하기

`--listen`을 주면, 기다리는 process가 없을 때 모든 주소에서 임시 listener를 엽니다. 연결을 받자마자 닫으므로, 서비스가 내려가 있어도 경로가 열려 있으면 판정은 `completed`입니다. 이미 기다리는 process가 있으면 `--listen`은 종료 코드 `2`로 멈추고 port를 빼앗지 않습니다. 임시 listener는 `--duration`, `--until`, `--stop-after`, Ctrl-C, 오류 중 어떤 경로로 끝나도 닫습니다.

`listener` metric에는 `state`(`present`, `none`, `unknown`, `temporary`), `process`, `pid`, `address`, `scope`가 들어갑니다.

### 파일 감시와 action (Linux·macOS)

`edc watch fs`는 기본으로 현재 디렉터리 바로 아래의 변경을 감시하고 출력합니다. `-r`이나 `--recursive`로 하위 디렉터리까지 감시하며, 새로 생성되거나 들어온 디렉터리도 등록합니다. 시작할 때 이미 있던 파일은 create 이벤트로 출력하지 않습니다. 디렉터리 symlink는 따라가지 않습니다.

```bash
edc watch fs
edc watch fs ./src -r
edc watch fs --event create --match text.txt --exec 'git-kit pull'
edc watch fs ./src --recursive --event modify --match '**/*.go' --exec 'go test ./...'
edc watch fs --rules docs/examples/watch.yaml --dry-run
edc watch fs --duration 1m --json events.jsonl
```

이벤트는 `create`, `modify`, `remove`, `rename`입니다. `rename`의 path는 원래 이름이며 감시 범위 안의 새 이름은 create로 나타날 수 있습니다. 파일 읽기(access)와 metadata-only 변경은 감지 대상이 아닙니다. `--event`는 쉼표로 여러 이벤트를 받으며 `--match`는 감시 루트 기준 glob입니다. `*.go`는 바로 아래 파일, `**/*.go`는 모든 깊이의 파일에 일치합니다. 하위 경로를 실제로 감시하려면 `--recursive`도 지정합니다.

터미널에서 `edc watch fs`는 한 변경의 이벤트를 한 줄로 합쳐 보여 줍니다. 이것이 `--smart`입니다. 이벤트를 200ms 동안 모았다가 결과만 출력합니다. 임시 파일에 쓰고 이름을 바꿔 교체하는 저장은 `CREATE "dir/final"  ← "final.tmp"`처럼 한 줄이 됩니다. 같은 200ms 안에 만들었다가 지운 파일은 `TEMP`로, 한 파일의 `MODIFY`가 여러 번이면 `×N`으로 보입니다. 이름 바꿈과 그 뒤의 create는 둘 사이에 다른 이벤트가 없을 때만 한 줄이 됩니다. 200ms의 끝에 걸친 변경은 두 줄로 보일 수 있습니다. pipe로 보낼 때, `--json`, `--no-smart`는 이벤트를 오는 대로 모두 출력합니다. `--smart`는 pipe에서도 합치기를 켜지만 `--json`과 함께 쓸 수 없습니다. 규칙과 요약은 원본 이벤트를 쓰므로, 요약의 이벤트 수가 화면에 보이는 줄보다 많을 수 있습니다.

한 디렉터리에서 같은 종류의 줄이 200ms 창 안에 50개를 넘으면 그 디렉터리를 `REMOVE "logs/2026/..."  ×1000`처럼 한 줄로 보입니다. 수는 묶인 항목의 수이고, 줄에는 모든 항목의 process가 나옵니다. 큰 `rm -rf`나 복사가 디렉터리마다 한 줄이 되므로 터미널이 이벤트를 따라갑니다. 50개 이하인 디렉터리의 항목은 줄마다 그대로 보이고, `--no-smart`는 모든 항목을 출력합니다.

같은 줄이 5초 안에 다시 나오면 새 줄을 쓰지 않고, 상태줄 바로 위의 줄을 고쳐 써서 `×N`을 붙입니다. 상태줄을 그리는 터미널에서만 동작합니다. 두 줄 사이에 안내나 action 같은 다른 출력이 끼면 새 줄로 시작합니다.

같은 모드에서 시끄러운 디렉터리도 알립니다. 한 디렉터리가 10초 동안 이벤트를 30건 이상 내고 그 시간 전체 이벤트의 절반 이상이면, stderr에 `힌트:`로 시작하는 한 줄을 출력합니다. 이 줄은 그 디렉터리를 빼는 `--exclude` 옵션을 보여 줍니다(예: `--exclude 'logs/**'`). 같은 디렉터리는 한 번만 알리고, 한 번 실행에서 최대 3개 디렉터리까지 알립니다. 감시 루트와 이름에 glob 문자가 든 디렉터리는 알리지 않습니다. stderr가 터미널이어야 하고, `--no-smart`로 끌 수 있습니다.

감시를 멈추면 요약 줄 아래에 표를 출력합니다. 이벤트가 가장 많은 디렉터리 5개를 횟수와 전체에서 차지하는 비율과 함께 보여 주므로, 무엇을 제외할지 고르는 데 쓸 수 있습니다. 이벤트가 10건 이상일 때만 출력합니다. `--json`에서는 출력하지 않고, `--no-smart`로 끌 수 있습니다. 감시 중에 디렉터리가 10,000개를 넘으면 이벤트가 많은 디렉터리를 우선해서 셉니다. 횟수 앞의 `~`는 실제 횟수가 더 적을 수 있다는 뜻입니다.

`fanotify` 드라이버에서는 줄 끝에 파일을 바꾼 process의 이름이 `주체 syslog-ng`처럼 붙습니다. 커널이 process를 알려 주고, edc는 이벤트가 도착할 때 그 이름을 읽습니다. 이미 끝난 process는 이름이 없고, `mv` 같은 짧은 명령은 이벤트를 읽기 전에 끝나는 일이 많아 이름이 나오지 않습니다. 한 줄에 합친 이벤트가 서로 다른 process에서 왔으면 이름을 한 번씩 모두 보이고(예: `주체 editor, formatter`), 3개를 넘으면 `+N`을 붙입니다. `inotify`는 process를 알려 주지 않고, `--no-smart`는 이름을 붙이지 않습니다. JSON 기록에는 드라이버가 알면 `pid`가 들어가고(이름을 몰라도), 이름을 알 때 `process`가 들어갑니다. 커널이 한 경로의 이벤트를 합치면 process는 첫 이벤트의 것입니다.

이름에는 두 가지 한계가 있습니다. 첫째, `edc`는 이벤트를 읽은 뒤에 `/proc/<pid>/comm`에서 이름을 읽습니다. 그 사이에 커널이 같은 PID를 새 process에 배정하면 줄에 새 process의 이름이 나옵니다. PID 번호 범위가 몇 ms 안에 한 바퀴 돌아야 해서 드물지만, 빈도는 알 수 없습니다. 정확히 고치려면 이벤트에 `pidfd`가 필요한데, 현재 이벤트 형식에서 커널이 `pidfd`를 지원하는지는 확인하지 못했습니다. 둘째, 합쳐진 줄은 200ms 창 안의 서로 다른 process 이름을 모두 기억하고, 비용은 이름 수에 비례합니다. 측정에서 이름 10만 개는 6.7 MiB, 100만 개는 85.5 MiB였습니다.

기본으로 `.git`, `node_modules`, `.venv`, `venv`, `__pycache__`, `.mypy_cache`, `.pytest_cache`, `.ruff_cache`, `.tox`, `.next`, `.gradle`을 모든 깊이에서 제외합니다. 빌드 결과물을 감시할 수 있도록 `build`와 `dist`는 제외하지 않습니다. `--exclude 'build/**'`처럼 제외 glob을 반복해서 추가할 수 있습니다. 기본 제외 디렉터리도 감시하려면 `--no-default-exclude`를 쓰며, 이때도 `--exclude`로 준 패턴은 적용됩니다.

Linux에서는 `--driver`로 감시 방식을 고릅니다. 기본값은 `auto`입니다.

- `fanotify`: 파일시스템 전체에 mark 하나를 겁니다. 시작할 때 트리를 훑지 않고, inotify watch 한도도 받지 않습니다. root(`CAP_SYS_ADMIN`)와 Linux 5.17 이상이 필요합니다.
- `inotify`: 디렉터리마다 감시를 등록한 뒤에 출력을 시작합니다. 트리가 크면 시간이 걸리며, stderr가 터미널이면 이 동안 안내를 출력합니다. 디렉터리 수가 `fs.inotify.max_user_watches`를 넘으면 오류로 멈춥니다.

`--recursive`이면 `auto`는 `fanotify`를 먼저 시도하고, 시작할 수 없으면 `inotify`를 씁니다. stderr가 터미널이면 그 이유를 한 줄로 알립니다. `--recursive`가 없으면 감시가 하나뿐이므로 `inotify`를 씁니다. 실제로 쓴 방식은 `ready` 기록의 `driver`에 나옵니다. `auto`가 `inotify`를 고르면 시작 줄과 `ready` 기록의 `driver_reason`에 이유(`not_recursive` 또는 `fanotify_unavailable`)가 나옵니다. `--driver`로 직접 고른 방식과 `fanotify`에는 이유가 없습니다. `--driver fanotify`를 지정했는데 `fanotify`를 시작할 수 없으면 이유를 출력하고 멈춥니다.

`fanotify`는 다음 경우에 시작할 수 없습니다.

- root로 실행하지 않았습니다.
- 커널이 Linux 5.17보다 오래되었습니다.
- 감시 루트가 있는 파일시스템이 `fanotify`에 필요한 file handle을 지원하지 않습니다. btrfs subvolume이 그 예입니다.

mark 하나는 파일시스템 하나만 감시합니다. 그래서 `--recursive`이면 감시 루트 아래에 마운트된 파일시스템마다 mark를 겁니다. sysfs나 devpts처럼 mark를 받지 않는 파일시스템이 있고, 감시 루트 밖의 디렉터리를 bind mount한 지점은 그 변경을 감시 루트 안의 경로로 알릴 수 없습니다. `edc`는 이런 마운트를 건너뛰고 stderr에 한 줄로 알리며, 건너뛴 마운트 아래의 변경은 알리지 않습니다. 이 변경이 필요하면 `--driver inotify`를 씁니다. `--exclude`에 걸린 마운트에는 mark를 걸지 않습니다.

`fanotify`는 파일시스템 전체의 이벤트를 받고, `edc`가 감시 루트 밖의 이벤트를 버립니다. 그래서 파일시스템이 바쁘면 CPU를 씁니다. 이벤트가 적게 올 때는 읽기 사이에 5ms를 기다립니다. CPU 사용이 부담되면 `--driver inotify`를 씁니다.

커널은 `edc`가 읽을 때까지 이벤트를 큐에 둡니다. 기본 큐는 16384건(`fs.fanotify.max_queued_events`, `fs.inotify.max_queued_events`)입니다. `edc`가 이벤트보다 느리게 읽으면 커널이 새 이벤트를 버리고 overflow 이벤트 하나를 보냅니다. 그러면 `edc`는 stderr에 한 줄을 알리고 감시를 이어 갑니다. 이 안내는 10초에 한 번만 냅니다. 버려진 변경은 출력, 규칙, 요약 어디에도 들어가지 않습니다. `fanotify`에서는 기억해 둔 디렉터리 경로도 비웁니다. 디렉터리 이름 변경을 놓쳤으면 그 경로가 틀리기 때문입니다. `inotify`에 `--recursive`를 쓸 때 디렉터리 생성을 놓치면 그 디렉터리를 감시하지 못하므로, 알림 뒤에 트리를 다시 훑어 빠진 디렉터리마다 watch를 겁니다. overflow 동안의 변경은 그대로 빠집니다.

터미널은 큰 `rm -rf`나 복사가 내는 이벤트보다 느리게 줄을 찍습니다. 그래서 `edc`는 출력이 밀린 동안 이벤트를 메모리에 최대 262,144건 둡니다. 큐가 다 차면 큐만 약 40MB를 씁니다. 출력이 초당 10,000줄을 찍는 동안 파일 400,000개를 만들고 지운 시험에서 `edc` 프로세스 전체는 약 350MB를 썼습니다. 이 큐까지 차면 출력이 큐의 절반을 소비할 때까지 새 이벤트를 버립니다. 버리기 시작할 때 한 줄, 다시 받기 시작할 때 버린 수를 담은 한 줄을 알립니다. 유실을 피하려면 `--exclude`로 범위를 줄이거나, 터미널보다 빠른 파일로 `--json` 출력을 보내세요.

macOS에서는 `watch fs`가 FSEvents를 사용합니다. stream 하나가 트리 전체를 감시하므로 파일 수만큼 file descriptor를 쓰지 않습니다. FSEvents는 변경을 최대 50ms 동안 모아서 보냅니다. macOS가 이벤트를 유실하면 `watch fs`는 그 디렉터리를 다시 훑어서 달라진 점을 `create`, `modify`, `remove`로 알립니다. 이때 이동은 `remove`와 `create`로 나옵니다. 한 번에 최대 200,000개 항목을 훑으며, 다시 훑었다는 사실과 상한에서 멈췄는지를 stderr에 한 줄로 알립니다. 제외한 디렉터리의 변경도 FSEvents가 보내지만 `edc`가 버립니다.

stdout이 터미널이고 `--json`을 쓰지 않으면 화면 맨 아래 줄에 통계를 보여 줍니다. 경과 시간, 이벤트 종류별 개수, 최근 10초 동안의 초당 이벤트 수, rule이 있을 때의 action 수와 실패 수, 마지막 이벤트 이후 지난 시간이 나오고, 1초마다 갱신합니다. 터미널이 좁으면 마지막 이벤트 이후 시간을 먼저 빼고, 그다음 초당 이벤트 수를 뺍니다. 감시가 끝나면 이 줄은 사라지고 요약 줄이 남습니다. pipe, 파일, JSON 출력에는 이 줄이 나오지 않습니다.

JSON 출력 파일과 stdout으로 연결된 일반 파일도 감시에서 제외하여 출력이 다음 이벤트를 만들지 않게 합니다. `--event`와 `--match`는 출력과 action에 공통으로 적용됩니다. rule 파일을 생략하면 기본 action은 없습니다.

rule 파일은 알 수 없는 key를 거부하는 YAML 문서 하나입니다. 아래 예시는 현재 디렉터리를 감시합니다. `directory`를 지정하면 rule 파일이 있는 디렉터리 기준으로 해석하며, CLI의 directory 인자가 우선합니다. rule의 `cwd`는 감시 루트 기준이고 기본값은 감시 루트입니다.

```yaml
recursive: true
exclude: [build/**]
rules:
  - name: pull-on-trigger
    events: [create]
    match: text.txt
    command: [git-kit, pull]
    debounce: 200ms
    timeout: 30s
  - name: test-on-go-change
    events: [create, modify]
    match: "**/*.go"
    command: [go, test, ./...]
    debounce: 500ms
```

```bash
edc watch fs --rules watch.yaml
```

| Key | 기본값 | 뜻 |
| --- | --- | --- |
| `directory` | 현재 디렉터리 | 감시 루트입니다. 상대 경로는 rule 파일이 있는 디렉터리 기준이며, 명령줄의 directory 인자가 우선합니다. |
| `recursive` | `false` | 하위 디렉터리까지 감시합니다. 명령줄에 `-r`이나 `--recursive`를 주면 그 값이 우선합니다. |
| `exclude` | 없음 | 제외할 glob입니다. 기본 제외 목록과 `--exclude`에 더해집니다. |
| `rules[].name` | `rule-N` | 출력과 `EDC_WATCH_RULE`에 쓰는 rule 이름입니다. 이름은 서로 달라야 합니다. |
| `rules[].events` | 네 가지 이벤트 모두 | action을 실행할 이벤트입니다. |
| `rules[].match` | `**` | 감시 루트 기준 glob입니다. |
| `rules[].command` | 없음, 필수 | action으로 실행할 argv입니다. |
| `rules[].cwd` | 감시 루트 | action을 실행할 디렉터리입니다. 상대 경로는 감시 루트 기준이고, 디렉터리가 있어야 합니다. |
| `rules[].debounce` | `--debounce`, 없으면 `200ms` | `500ms` 같은 Go duration입니다. |
| `rules[].timeout` | `--timeout`, 없으면 `30s` | `5m` 같은 Go duration입니다. |

rule 파일에는 rule을 최대 128개, 크기는 최대 1 MiB까지 둘 수 있습니다. `--rules`와 `--exec`는 함께 쓸 수 없습니다. 알 수 없는 key가 있으면 감시를 시작하기 전에 오류로 멈춥니다.

`--exec`는 `/bin/sh -c`로 실행하고 YAML의 `command`는 shell 없이 argv 그대로 실행합니다. shell alias는 불러오지 않으므로 실행 가능한 command 이름을 사용합니다. 파일명은 command 문자열에 자동 삽입하지 않으며 `EDC_WATCH_ROOT`(절대 경로), `EDC_WATCH_PATH`(상대 경로), `EDC_WATCH_EVENT`, `EDC_WATCH_RULE` 환경변수로 전달합니다. shell에서 파일명을 사용할 때는 `"$EDC_WATCH_PATH"`처럼 인용합니다.

전체 action은 한 번에 하나씩 실행합니다. 기본 debounce는 200ms이며 rule별 마지막 이벤트를 기준으로 연속 이벤트를 묶습니다. 실행 중 추가 이벤트는 rule당 한 건으로 묶어서 실행 종료 후 다시 실행합니다. `--dry-run`은 일치한 action을 표시하되 실행하지 않습니다. 커맨드가 감시 대상 파일을 변경하면 다시 조건에 맞을 수 있으므로 출력 경로를 제외하거나 match 범위를 좁힙니다.

action의 stdin은 연결하지 않습니다. 기본 timeout은 30s이며 `--debounce`와 `--timeout`은 rule에 값이 없을 때의 기본값입니다. stdout·stderr를 합쳐 최대 64 KiB까지 결과에 표시합니다. 실패나 timeout 뒤에도 감시는 계속하며, 실패한 action이 있으면 감시 종료 코드가 `1`입니다. `Ctrl-C`나 `--duration` 만료 시 실행 중인 action의 process group을 종료하고 대기 중인 action은 실행하지 않습니다. 변경이 없는 정상 감시는 종료 코드 `0`, 옵션·출력 오류는 `2`입니다. 감시 루트 삭제·이름 변경과 watcher 오류는 오류로 종료합니다. 이벤트 overflow는 감시를 멈추지 않고, `summary`가 잃은 수를 알립니다.

`--json`은 `ready`, `event`, `action_start`, `action_result`, `summary`를 JSON Lines로 씁니다. `summary`에는 `incomplete`가 있습니다. 감시가 이벤트를 놓쳤으면 `true`이고, 그때 `overflows`(커널 큐가 넘친 횟수), `dropped`(`edc`가 버린 이벤트 수), `rescans`(macOS에서 다시 훑은 디렉터리 수)가 함께 나옵니다. 텍스트 요약 줄도 `불완전:` 뒤에 같은 수를 보입니다. 종료 코드는 바뀌지 않습니다. action 출력은 `action_result.output` 안에 있어 JSON stream을 섞지 않습니다. 감시는 로컬 filesystem을 대상으로 하며 저장 방식에 따라 이벤트가 합쳐지거나 여러 번 발생할 수 있습니다. 모든 파일 작업을 기록하는 audit 기능은 아닙니다.

#### 예시: 변경되면 Docker Compose 다시 적용

Compose 프로젝트 디렉터리에 `watch.yaml`을 둡니다.

```yaml
directory: .
rules:
  - name: compose-up
    events: [create, modify]
    match: compose.yaml
    command: [docker, compose, up, -d]
    debounce: 1s
    timeout: 5m
```

```bash
edc watch fs --rules /srv/myapp/watch.yaml --dry-run
edc watch fs --rules /srv/myapp/watch.yaml
```

`directory: .`는 rule 파일이 있는 디렉터리를 뜻하므로, 어느 디렉터리에서 실행해도 같은 곳을 감시합니다. action도 그 디렉터리에서 실행합니다.

`events`에는 `create`를 넣습니다. 편집기 중에는 임시 파일에 쓴 뒤 대상 이름으로 바꿔 저장하는 것이 많습니다. 이렇게 저장하면 대상 파일에 `modify` 없이 `create` 이벤트만 생기므로, `modify`만 지정한 rule은 실행되지 않습니다.

`timeout`은 명령에 필요한 시간보다 길게 잡습니다. 기본값은 30초인데, 이미지를 받거나 빌드하면 그보다 오래 걸릴 수 있습니다. 시간을 넘기면 명령을 멈추고 감시는 계속합니다.

#### 서비스로 계속 실행하기

`edc watch fs`에는 백그라운드 실행 옵션이 없습니다. Ctrl-C나 SIGTERM을 받거나 `--duration`이 끝나면 멈춥니다. 로그아웃이나 재부팅 뒤에도 감시를 이어 가려면 Linux에서는 systemd 서비스로 실행합니다.

`/etc/systemd/system/edc-watch-myapp.service`를 만듭니다.

```ini
[Unit]
Description=edc watch fs for myapp
After=docker.service
Wants=docker.service

[Service]
ExecStart=/usr/local/bin/edc watch fs --rules /srv/myapp/watch.yaml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

서비스를 켜고 출력을 확인합니다.

```bash
systemctl daemon-reload
systemctl enable --now edc-watch-myapp
journalctl -u edc-watch-myapp -f
```

- `User=`가 없으면 서비스와 action이 root로 실행됩니다. 그러면 `watch.yaml`, `compose.yaml`이나 그 디렉터리를 바꿀 수 있는 사용자가 root로 다른 명령을 실행하거나 다른 Compose 구성을 적용하게 할 수 있습니다. 이 파일과 그 디렉터리, `/`까지의 모든 상위 디렉터리는 `chown root:root`와 `chmod go-w`처럼 root만 쓸 수 있게 합니다. 상위 디렉터리에 쓸 수 있는 사용자는 프로젝트 디렉터리를 통째로 바꿔 놓을 수 있기 때문입니다. 그러므로 프로젝트는 홈 디렉터리가 아니라 `/srv`처럼 root가 소유한 경로에 둡니다. 또는 `User=`로 action에 필요한 권한만 가진 계정을 지정합니다. `docker` 그룹에 속한 계정도 Docker daemon을 거쳐 호스트의 root 권한을 얻습니다.
- `ExecStart`에는 `edc`의 절대 경로를 씁니다. `command -v edc`로 확인할 수 있고, `install.sh`는 Linux에서 기본으로 `/usr/local/bin`에 설치합니다.
- systemd는 셸 시작 파일을 읽지 않습니다. 기본 `PATH`는 `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin`이므로, 다른 디렉터리에 있는 명령은 절대 경로로 쓰거나 `Environment=PATH=...` 줄을 추가합니다.
- `systemctl stop`은 SIGTERM을 보냅니다. 이때 `edc`는 Ctrl-C와 같이 실행 중인 action을 끝내고 요약을 출력한 뒤 종료합니다.
- 감시 루트가 지워지거나 이름이 바뀌면 `edc`는 종료 코드 `1`로 멈춥니다. `Restart=always`가 `RestartSec` 뒤에 감시를 다시 시작합니다.
- 터미널이 없으면 `edc`는 rule에 맞지 않는 이벤트도 한 줄씩 출력하고, journald가 이 줄을 모두 보관합니다. journal이 커지지 않게 하려면 `--exclude`나 더 좁은 감시 루트를 씁니다. JSON Lines를 파일로 남기려면 `--json <file>`을 씁니다.

macOS에서는 같은 명령을 launchd agent로 실행합니다.

### 경로와 interface

![edc net interfaces, edc net route example.com, edc net ping example.com이 각각 PASS와 결과 한 줄을 출력하는 화면](media/net.gif)

### 경로 MTU

`edc net mtu`는 조각나지 않고 host까지 가는 가장 큰 packet 크기를 잽니다.

```bash
edc net mtu example.com
edc net mtu --max 1400 10.0.0.5
```

`edc`는 Don't Fragment를 켠 ICMP echo를 보냅니다. 576 bytes(IPv6는 1280)에서 시작해 경로 interface의 MTU까지 이분 탐색합니다.

결과에는 경로 MTU, interface MTU, 둘의 차이, 그 경로에 맞는 TCP MSS가 나옵니다.

- `PASS`: 경로 MTU가 interface MTU와 같습니다.
- `WARN`: 경로 MTU가 interface MTU보다 작거나, 큰 packet이 ICMP 응답 없이 사라집니다.
- `SKIP`: 가장 작은 크기에서도 ICMP echo 응답이 없습니다. TCP로 점검합니다.

큰 packet이 ICMP "fragmentation needed" 없이 사라지면 `edc`는 PMTU 블랙홀로 보고합니다. 이때 TCP handshake는 되지만 큰 응답이 멈춥니다.

차이 값은 원인을 짚는 힌트일 뿐 판정이 아닙니다. 50~80 bytes 차이는 IPsec ESP, WireGuard, VXLAN 같은 tunnel 오버헤드에서 흔합니다.

더 작은 크기까지만 시도하려면 `--max N`을 줍니다. interface MTU보다 큰 크기는 시도하지 않습니다.

블랙홀이 있으면 실패하는 크기마다 약 2초가 걸립니다. 결과가 범위로 나오면 `--timeout`을 늘려 다시 실행합니다.

macOS에서 IPv6를 재려면 root가 필요합니다. `sudo edc net mtu <host>`로 실행합니다.

## 어디에 있는가

`edc where`는 두 질문에 한 번에 답합니다. 이 host에서 어느 클라우드 지역이 가까운지, 그리고 이 망이 어떤 모습인지.

```bash
edc where
edc where --provider aws        # 사업자 하나만
edc where --count 5 -v          # 더 여러 번 재고 사업자별로 모두 보기
```

`edc`는 지역마다 공개 endpoint에 TCP handshake만 열고 끊습니다. 요청을 보내지 않고 본문도 읽지 않으므로 값에는 왕복 시간만 남습니다. 이름은 한 번만 풀고 그 주소로 연결해 DNS 시간이 거리 값에 섞이지 않게 합니다.

표는 endpoint를 도시로 묶고 도시마다 가장 빠른 사업자를 남깁니다. 사업자별 값을 모두 보려면 `-v`를 씁니다.

| 사업자 | endpoint |
|---|---|
| `aws` | `s3.<region>.amazonaws.com` |
| `gcp` | `storage.<region>.rep.googleapis.com` |

Azure는 넣지 않았습니다. 리전 이름이 붙은 공개 주소가 실제로 그 리전에서 끝나지 않아 값이 거리를 따르지 않습니다.

`edc where`는 public IP와 ASN, anycast가 고른 Cloudflare PoP, 그리고 로컬 망의 모습도 함께 보여 줍니다.

- NAT 뒤인지, 아니면 interface가 public 주소를 직접 쓰는지
- carrier-grade NAT 뒤인지. `100.64.0.0/10` 대역이 그 표시입니다
- tunnel을 지나는지. 기본 경로 interface가 그 표시입니다

terminal에서는 몇 곳을 확인했는지 진행 줄로 보여 줍니다. `q`로 취소합니다.

기본 화면에는 주소를 그대로 씁니다. `--redact`를 주면 화면과 JSON 출력에서 가립니다.

![edc where가 public IP와 ASN, Cloudflare PoP, route, NAT 모습, 왕복 시간 순으로 가까운 지역을 보여 주는 화면](media/where.gif)

데모 화면은 public IP를 `222.XXX.XXX.XXX`로 가리고, route 주소를 사설 예시 주소로 바꿨습니다.

`edc`는 확인한 것만 밝힙니다. 지터로 회선 종류를 짐작하지 않습니다. 지터는 숫자로 남기고 판단은 사용자에게 맡깁니다.

## Probe 임계값

`edc tls check`는 인증서 만료가 30일보다 적게 남으면 warning을 냅니다. `--min-days`를 지정하면 그보다 이른 만료를 실패로 처리합니다.

`edc http check`는 4xx 응답에 warning을, 5xx 응답에 실패를 냅니다. `--expect-status`를 지정하면 그 code만 통과하고 나머지는 실패입니다.

대상에 scheme이 없으면 `edc http check`는 `http://`를 붙입니다. `edc http check naver.com`은 `http://naver.com`을 요청하고 redirect를 따라갑니다. `url` metric에는 실제로 요청한 주소가 남습니다. TLS endpoint를 바로 확인하려면 `https://`를 씁니다.

서버가 redirect를 보내면 `edc http check`는 요청마다 status, URL, 시간 값, peer를 차례로 보여 줍니다. `-v`를 붙이면 응답마다 header가, 마지막 응답에는 본문 앞부분이 더해집니다. `Authorization`, `Cookie`, `Set-Cookie` 같은 인증 header의 값은 가립니다. JSON에는 요청마다 기록이 `hops` metric에 남습니다. `edc doctor -v`도 같은 목록을 보여 줍니다.

`curl -H`처럼 `-H 'Name: value'`로 요청 header를 넣을 수 있고, 여러 번 줄 수 있습니다. `-H 'Host: name'`은 Host header를 바꿉니다. redirect가 다른 host로 가면 그 요청에는 `Authorization`과 `Cookie`가 실리지 않습니다. 요청마다 보낸 header는 `-v`로 확인합니다.

`--body page.html`은 마지막 응답의 본문 전체를 파일로 저장합니다. `--body -`는 본문을 stdout에 쓰고, 결과는 stderr로 보냅니다. stdout이 터미널이면 본문의 제어 문자를 escape해서 씁니다. 본문은 10 MiB까지만 읽고, 그보다 길면 잘랐다고 알려 줍니다. 같은 이름의 파일이 있으면 덮어씁니다. option은 URL 앞이나 뒤에 둘 수 있습니다.

```bash
edc http check http://example.com
edc http check -v -H 'Authorization: Bearer <token>' https://example.com/api
edc http check https://example.com/api --body - | jq .
```

```bash
edc tls check --min-days 14 example.com:443
edc http check --expect-status 200 https://example.com/health
```

실패는 exit code `1`을 돌려줍니다. 이 option을 cron에 넣으면 synthetic check가 됩니다.

![edc tls check가 PASS를 준 뒤, --min-days 90이 인증서 남은 일수를 기준 미달로 판정해 FAIL과 ERROR 블록을 출력하는 화면](media/tls.gif)

![edc http check가 HTTP 200으로 PASS를 준 뒤, --expect-status 404가 기대값 불일치로 FAIL을 출력하는 화면](media/http.gif)

두 데모 모두 통과 한 번과 임계값 실패 한 번을 보여 줍니다.

## Probe 진행 줄

stdin과 stdout이 모두 terminal이면 단일 probe command는 진행 줄 하나를 보여 줍니다. 그 줄에는 probe 이름, target, 경과 시간, command의 마지막 출력 줄이 들어갑니다.

```
⠋     net.trace                 example.com  2.9s  ·   4  <ip:778fad8d>  5.573 ms
```

`edc`는 probe가 300밀리초보다 오래 걸릴 때만 이 줄을 띄웁니다. 빨리 끝나는 probe는 결과만 출력합니다.

취소하려면 Ctrl-C를 누릅니다. `edc`는 command를 멈추고 exit code `4`를 돌려줍니다.

이 줄은 언제나 한 줄입니다. 긴 출력은 terminal 너비에서 잘립니다.

## 빠진 인자

인자 없이 command를 실행하고 stdin이 terminal이면 `edc`는 값을 묻습니다. 그 뒤에 값을 넣은 명령을 출력하므로 다음부터는 바로 칠 수 있습니다.

```bash
$ edc doctor
대상 (host 또는 URL): example.com
→ edc doctor example.com
```

`edc doctor`와 개별 probe command가 대상을 묻습니다. 질문에는 usage에 나오는 인자 형태를 그대로 씁니다. `edc tcp check`는 `host:port`를, `edc http check`는 `URL`을 묻습니다.

`edc capture`는 `--interface`가 필요합니다. 없으면 주소가 붙은 interface를 나열하고 기본 경로가 쓰는 것을 표시합니다. 이름을 치는 대신 줄을 고릅니다.

```bash
$ edc capture
어느 interface를 잡을까요?
> en0        192.168.1.92   기본 경로
  bridge100  192.168.139.3
→ edc capture --interface en0
```

command 묶음은 어떤 command를 실행할지 묻습니다. `edc dns`, `edc net`, `edc report`, `edc route`, `edc change`, `edc disk`, `edc history`, `edc completion`이 각자의 command를 짧은 설명과 함께 보여 줍니다. `edc report show`와 `edc report diff`는 이어서 현재 디렉터리의 report를 나열합니다.

`edc log`는 묻지 않습니다. 인자 없이 실행하면 사용 형태와 예시를 출력하고 exit code `2`를 돌려줍니다.

`edc change confirm`, `edc change rollback`, `edc route rollback`은 아직 대기 중인 변경을 나열합니다. run id를 옮겨 적는 대신 고릅니다.

stdin이 terminal이 아니면 `edc`는 usage를 출력하고 exit code `2`를 돌려줍니다. script의 동작은 그대로입니다. `edc`는 command에 꼭 필요한 값만 묻고, `--duration`이나 `--filter` 같은 선택 설정은 묻지 않습니다.

`edc change apply`와 `edc route switch`는 예외입니다. host를 바꾸므로 값을 모두 flag로 받습니다. 되돌릴 수 없는 command는 다시 칠 수 있는 형태로 남아야 합니다.

## Doctor 실시간 화면

![edc doctor가 네트워크 probe를 실행하고 결과를 요약하는 화면](media/doctor.gif)

DNS·TCP·TLS·HTTP 점검에서 warning이나 실패가 나오면 수동 조사 명령의 템플릿을 순서대로 보여 줍니다. 각 점검 결과는 독립적이며, 표시 순서가 인과관계를 뜻하지는 않습니다. JSON report에는 제안을 넣지 않습니다. 제안한 명령을 실행할 때는 placeholder를 실제 대상으로 바꾸세요.

데모는 기본 언어인 영어입니다. `EDC_LANG=ko`로 한국어를 선택합니다. 데모 소스는 [`docs/tape/`](tape)에 있으며, `vhs docs/tape/doctor.tape`로 다시 만듭니다.

stdin과 stdout이 모두 terminal이면 `edc doctor`는 probe마다 줄 하나를 보여 주고 probe가 끝날 때 그 줄을 갱신합니다. 끝난 줄은 화면에 남습니다. 그 뒤에 상세와 요약이 따라옵니다.

`edc doctor --all-ips example.com`은 DNS가 반환한 IP마다 직접 접속해 TCP·TLS·HTTP 결과를 보여 줍니다. Host와 TLS SNI는 원래 hostname을 유지합니다. 이 HTTP 검사는 응답 header까지만 읽고 redirect를 따라가거나 proxy를 사용하지 않습니다. 공개 IP의 origin ASN과 등록된 ASN holder는 RIPEstat에서 조회하며, 조회 실패는 endpoint 상태에 영향을 주지 않습니다. IP 하나라도 실패하면 `endpoints.check`가 실패합니다. 이 검사로 LB 존재 여부나 서버의 실제 물리적 위치를 확정할 수는 없습니다.

취소하려면 Ctrl-C를 누릅니다. `edc`는 돌던 probe를 멈추고 exit code `4`를 돌려줍니다.

stdin이나 stdout이 terminal이 아니거나, `--json`을 지정했거나, `NO_COLOR`가 설정되면 `edc`는 기다렸다가 마지막에 모든 줄을 출력합니다.


## 네트워크 품질

`quality`는 처리량과 응답성을 측정합니다. macOS에서는 `networkQuality`를, Linux에서는 내장 응답성 측정을 사용합니다. 설정한 서버에 측정용 트래픽을 발생시킵니다.

```bash
edc quality --timeout 60s
edc quality --server https://example.com/.well-known/nq
```

`--server`에는 일반 웹페이지가 아니라 응답성 측정 설정 URL을 지정합니다. 기본값은 Apple의 `https://mensura.cdn-apple.com/api/v1/gm/config`이며, 설정 파일의 `defaults.quality.server`로도 바꿀 수 있습니다. 측정한 경우 download·upload 처리량, RPM 응답성, 기본 RTT를 표시하고, 측정하지 못한 값은 생략합니다.
