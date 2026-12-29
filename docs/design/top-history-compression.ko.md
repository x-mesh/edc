# edc top 기록 압축 저장 설계안

상태: 1단계(블록 형식과 조회)와 3단계(긴 기간 조회)를 구현했습니다. 블록을 쓰는 코드는 아직 없습니다.

## 요약

아래 표는 payload만 압축한 처음 추정입니다. 지표 열을 더한 실제 용량은 30일 110 MB(1/59)이며 [3단계 결과](#3단계-결과)에 있습니다.

`edc top` 기록에서 지난 시간의 행을 1시간 단위 블록으로 모아 `github.com/x-mesh/fastcompress/zstd` 수준 1로 압축합니다. 30일 기록이 약 6.5 GB에서 약 72 MB(1/90)로 줄어듭니다.

| 항목 | 30일 용량 | 근거 |
|---|---|---|
| 압축 블록 | 62 MB | 하루치 실측 × 30 |
| 아직 압축하지 않은 최근 1시간 | 최대 9 MB | 현재 DB 217 MB/일 ÷ 24 |
| 블록 요약 | 약 1 MB | 추정, 재지 않음 |
| 합계 | 약 72 MB | |

블록만 보면 1/105이고, 최근 구간까지 합치면 1/100에 조금 못 미칩니다.

기록 CPU는 하루 약 10초 늘어납니다. 지금 `top serve`가 쓰는 하루 약 2,400초의 0.4%입니다.

| 작업 | CPU 시간/일 |
|---|---|
| 행을 JSON에서 읽어 항목별로 모으기 | 6.4~7.0초 |
| zstd-1 압축 | 0.1초 |
| 압축한 행 삭제 (시간당 0.12초) | 2.9초 |

## 왜 이렇게 줄어드는가

- 호스트 표본의 약 80%는 거의 바뀌지 않는 `network_limits`입니다.
- 하루의 프로세스 행 28.9만 개는 프로세스 약 1,050개의 반복입니다.
- 지금은 프로세스 행마다 JSON 전체를 저장하고 인덱스 4개를 둡니다.

## 저장 형식

기존 테이블은 그대로 두고 테이블 하나를 더합니다.

```sql
CREATE TABLE top_blocks (
  id INTEGER PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id),
  from_ns INTEGER NOT NULL,
  to_ns INTEGER NOT NULL,          -- 마지막 표본의 time_ns
  format INTEGER NOT NULL,         -- 1
  samples INTEGER NOT NULL,
  process_rows INTEGER NOT NULL,
  min_sample_id INTEGER NOT NULL,
  max_sample_id INTEGER NOT NULL,
  max_process_id INTEGER NOT NULL,
  host BLOB NOT NULL,              -- zstd frame
  processes BLOB NOT NULL,         -- zstd frame
  host_columns BLOB NOT NULL,      -- SQL column 값, 이진 형식
  process_columns BLOB NOT NULL,
  summary BLOB NOT NULL            -- 명령별 합, zstd로 압축한 JSON
);
CREATE INDEX top_blocks_run_time ON top_blocks(run_id, from_ns);
CREATE INDEX top_blocks_time ON top_blocks(from_ns);
```


블록 하나는 실행(run) 하나의 1시간(UTC 정시 기준)입니다.

압축 전 내용은 줄마다 `["항목", [값, ...]]` 하나인 JSON입니다.

- `host`: 표본 payload의 항목별 열
- `processes`: `(pid, started)`로 묶은 뒤 항목별 열
- 정수 ID(`sample id`, `process row id`)는 앞 값과의 차이로 저장
- 항목 순서와 프로세스 묶음 순서는 고정

`null`과 없는 항목은 같게 다룹니다. 복원한 JSON을 `historyTopSample`, `topProcessSample`로 읽은 결과가 원본과 같아야 합니다.

줄 단위 JSON이므로 필요한 항목의 줄만 해석할 수 있습니다. 프로세스를 따로 둔 이유는 호스트 지표만 읽는 조회가 프로세스 frame을 풀지 않게 하기 위해서입니다.

### ID 저장 방식

| 방식 | 30일 블록 용량 |
|---|---|
| ID 저장 안 함 (순서와 연결을 잃음) | 57.8 MB |
| ID 그대로 | 82.3 MB |
| ID를 차이값으로 (채택) | 61.8 MB |

## 기록

1. 지금처럼 `top_samples`, `top_process_samples`에 행으로 씁니다.
2. 시간이 바뀌면 지난 시간의 행을 읽어 블록을 만듭니다. 압축은 쓰기 transaction 밖에서 합니다.
3. transaction 하나에서 블록을 넣고 원래 행을 지웁니다. 중간에 죽으면 행이 그대로 남습니다.
4. 시작할 때, 끝난 시간의 행이 남은 실행이 있으면 같은 방법으로 압축합니다.

압축은 기록 queue(16칸)를 막지 않도록 `writeLoop`과 다른 goroutine에서 합니다. DB 연결이 하나라서 읽기와 삭제 동안에는 쓰기가 기다립니다. 1초 간격 대시보드 기록에서 queue가 넘치지 않는지 확인해야 합니다.

`serve`와 대시보드가 같은 DB를 동시에 압축할 수 있습니다. 삭제 transaction 안에서 대상 행의 수를 다시 확인하고, 다르면 그 블록을 버립니다.

### ID 재사용 방지

`top_samples.id`는 `AUTOINCREMENT`가 아니어서, 행을 모두 지우면 1부터 다시 쓸 수 있습니다. `sample id`는 `history process`의 표본 지정에 쓰이므로 겹치면 안 됩니다. 새 행의 ID는 기록 transaction 안에서 다음 값으로 직접 정합니다.

```text
max(top_samples의 max(id), top_blocks의 max(max_sample_id)) + 1
```

프로세스 행 ID도 같은 방식입니다.

## 조회

블록이 있는 DB를 읽기로 열면 `top_samples`와 `top_process_samples`를 같은 이름의 temp 가상 테이블(`history_vtab.go`)로 가립니다. 가상 테이블은 `main`의 행과 블록의 행을 함께 냅니다. 조회 SQL은 바꾸지 않았습니다.

처음 안은 조회 코드를 Go reader로 바꾸는 것이었습니다. 가상 테이블은 SQL 필터와 집계를 SQLite에 그대로 맡겨 결과가 달라질 곳이 적습니다.

- 가상 테이블은 같은 연결에 query할 수 없어 별도의 읽기 handle을 씁니다. cursor 하나의 블록 목록과 행은 한 transaction에서 읽습니다.
- `time_ns` 순서를 직접 내므로 `ORDER BY ... LIMIT`이 차면 나머지 블록을 풀지 않습니다.
- SQL 지표 column의 값은 기록할 때와 같은 함수(`historyHostValues`, `historyProcessValues`)로 payload에서 계산합니다.
- 조회가 `payload`를 읽지 않으면 `network_limits`처럼 큰 항목은 해석하지 않습니다.
- 블록 확인은 DB를 열 때 `user_version`으로 합니다. 2단계에서는 압축하는 쪽이 읽기 handle을 열기 전에 버전을 올려야 합니다.

## 3단계 결과

블록마다 payload 말고 두 가지를 더 저장합니다.

- 지표 열(`history_columns.go`): SQL column 값을 열마다 길이를 앞에 둔 이진 형식으로 저장합니다. `payload`를 읽지 않는 조회는 JSON을 해석하지 않고 요청한 열만 풉니다. 이력 API가 읽는 값 8개는 숨은 열 `serve_metrics`에 둡니다.
- 명령별 요약: `history overview`의 프로세스 순위를 구간 안에 다 든 블록은 요약으로, 걸친 블록과 행은 행으로 더합니다.

`history overview`의 지표 계산은 지표마다 2~3번이던 조회를 한 번으로 바꿨습니다. 행 DB에도 적용되며, 하루치 운영 DB에서 출력이 같았습니다.

### 용량

운영 DB 하루치를 30일로 늘린 블록 DB(780블록)로 쟀습니다.

| 항목 | 30일 |
|---|---|
| payload | 약 62 MB |
| 지표 열 | 약 47 MB |
| 명령별 요약 | 약 2 MB |
| 합계 | 110 MB (6.5 GB의 1/59) |

payload에서 지표 열과 겹치는 항목을 빼면 payload가 하루 2.05 MB에서 1.02 MB로 줄어드는 것을 쟀습니다. 합계는 약 80 MB가 될 것으로 추정합니다. payload를 열에서 다시 조립해야 해서 구현하지 않았습니다.

### 조회 시간

| 조회 (30일 블록 DB) | 시간 | 최대 메모리 |
|---|---|---|
| `history top` | 0.12초 | 48 MB |
| `history process --process edc` | 0.43초 | 66 MB |
| `history trend --metric cpu_pct` | 1.2초 | 43 MB |
| `history overview` 1시간 | 0.8초 | 51 MB |
| `history overview` 30일 | 4.2초 | 재지 않음 |
| 이력 API `step=1h` 30일 | 페이지당 1.2초, 3페이지 | 재지 않음 |
| `history trend --process edc` 30일 | 278초 | 113 MB |

`history trend --process`는 표본마다 프로세스 테이블을 다시 찾아 느립니다. 행 DB도 같은 query가 24시간에 234초 걸렸으므로(블록 DB는 6.4초), 블록이 만든 문제는 아닙니다. 따로 고쳐야 합니다.

30일 행 DB는 만들지 않아 같은 구간의 행 DB 시간과는 비교하지 않았습니다.

## 호환성

- 첫 블록을 쓸 때 `user_version`을 2로 올립니다. 이전 `edc`는 이 DB를 읽기와 쓰기 모두 거부합니다. 올리지 않으면 이전 `edc`가 압축 구간을 빠뜨린 결과를 조용히 내기 때문입니다.
- 새 `edc`는 버전 1과 2를 모두 읽습니다. 1단계의 `edc`는 버전 2 DB를 쓰기로 열지 않습니다.
- `--group` 조회는 HTTP API를 쓰므로 조회하는 쪽의 버전은 영향이 없습니다.
- 버전 2 DB는 snapshot 기록도 이전 `edc`에서 열 수 없습니다. 그래서 처음에는 옵션을 준 경우에만 압축합니다.

## 기존 DB 처리

- 옵션을 켜면 남아 있는 지난 행을 오래된 것부터 한 블록씩 압축합니다. 7.8일치면 약 190블록입니다.
- 행을 지워도 파일은 줄지 않습니다. 빈 페이지는 다시 쓰입니다. 파일을 줄이려면 `edc history prune --vacuum`처럼 `VACUUM`을 한 번 실행해야 하며, 그동안 기록이 막힐 수 있습니다.

## 구현 단계

| 단계 | 내용 | 완료 기준 |
|---|---|---|
| 1 (완료) | 블록 encode/decode와 가상 테이블. 압축은 쓰지 않음 | 같은 기록을 행과 블록으로 만든 두 DB의 모든 조회 결과가 같음 |
| 3 (완료) | 지표 열, 명령별 요약, 긴 기간 조회 | 30일 DB에서 이력 API가 10초 안에 응답 |
| 2 | `--compress` 옵션, 압축과 삭제, ID 지정, 정리 | 중단, 동시 writer, 전체 삭제 뒤 ID 시험 통과 |
| 4 | 기본값 전환 여부 결정 | 운영 DB에서 용량과 queue 오류 확인 |

2단계에서 압축할 때 드는 CPU는 지표 열과 요약을 만드는 몫만큼 위 추정보다 커집니다. 2단계에서 다시 잽니다.

보존 기간 기본값(7일)을 30일로 바꾸는 것은 이 설계와 별개로 정합니다.

## 검토하고 택하지 않은 방법

| 방법 | 택하지 않은 이유 |
|---|---|
| 블록을 임시 SQLite 테이블로 풀어 기존 SQL 사용 | 30일이면 프로세스 행 약 880만 개를 다시 만들어야 함 |
| 하루 단위 블록 | 압축하지 않은 구간이 최대 217 MB가 됨 |
| 표준 gzip-6 | 앞선 측정에서 zstd-1보다 크고(68 MB 대 57 MB) 압축이 느림 |
| `network_limits` 중복만 제거 | 절감 약 18%(추정) |
| 5분 간격, 프로세스 기록 없음 | 프로세스 기록과 짧은 급증을 잃음 |

## 측정 조건과 한계

- 8코어 Xeon Silver 4112, load 4~5, 낮은 우선순위
- `top serve` 기본 설정(10초 간격, 프로세스 상위 20)의 운영 DB에서 최근 하루치
- 호스트 1대의 하루치만 쟀으므로, 프로세스 종류와 명령줄 길이가 다르면 비율이 달라집니다.
- 압축 중 쓰기 지연과 압축 CPU는 재지 않았습니다.
