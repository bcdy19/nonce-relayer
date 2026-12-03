# nonce-relayer

여러 서명 지갑으로 트랜잭션을 대신 보내 주는 릴레이어입니다. 한 번 내준 논스는 확정될 때까지 따라가면서, 중복, 빈칸, 멈춤, 유실, reorg를 찾아 복구합니다.

Anvil에서 장애 시나리오 7개와 부하 테스트를 돌렸고, Sepolia에서도 같은 동작을 확인했습니다([docs/sepolia.md](docs/sepolia.md)).

## 로컬에서 실행

필요한 것: Docker, Go 1.25, Node 22(콘솔 빌드)

```bash
make up         # Postgres(127.0.0.1:54349), Anvil(127.0.0.1:8546, 2초마다 블록 생성)
make e2e        # 인스턴스 3개, 전송 300건, 도중에 하나를 SIGKILL, 마지막에 검사
make scenarios  # 장애 시나리오 7개, 리포트는 docs/scenarios
make load       # 프로세스 3개에 초당 30건씩 60초, 도중에 하나를 SIGKILL 후 재시작
make test
```

`make e2e` 결과 예시입니다. relayer-2가 죽은 뒤 그 지갑(signer-5)은 relayer-1이 epoch 3으로 이어받았습니다. 모든 지갑에서 체인의 논스와 릴레이어의 다음 논스가 같습니다.

```text
>>> relayer-2 killed with SIGKILL
    4.9s  map[pending:240 queued:60]
    7.3s  map[confirmed:64 pending:236]
   11.9s  map[confirmed:300]
all settled in 11.938s
signer     next nonce      chain   open  confirmed  lease
signer-1           63         63      0         63  relayer-3 (epoch 1)
signer-2           63         63      0         63  relayer-1 (epoch 1)
signer-3           63         63      0         63  relayer-1 (epoch 1)
signer-4           63         63      0         63  relayer-3 (epoch 1)
signer-5           48         48      0         48  relayer-1 (epoch 3)

OK: no gaps, no duplicates, chain matches
```

인스턴스를 직접 띄울 때:

```bash
make relayer                                        # API와 콘솔 http://127.0.0.1:8100
make relayer ADDR=127.0.0.1:8101 INSTANCE=relayer-2 # 다른 터미널에서
make send N=200 API=http://127.0.0.1:8100,http://127.0.0.1:8101
make check
```

## 콘솔

relayer가 `http://127.0.0.1:8100`에서 콘솔도 함께 보여 줍니다(`web/`, React).

![Sepolia 부하 테스트 뒤의 논스 타임라인](docs/images/console-timeline.webp)

*Sepolia 부하 테스트 DB를 읽기 전용으로 연 화면입니다. signer-2의 논스 26~50이 모두 확정됐습니다. 논스 35는 relayer-2가 죽은 뒤 relayer-1이 임대 세대 2로 이어받아 처음 배정한 논스입니다.*

- **상단**: 체인, 최신 블록과 base fee, 살아 있는 인스턴스와 각자 쥔 지갑
- **현황**: 요청 상태별 건수, 서명 종류(원본·교체본·0 ETH 채움), 복구한 일(노드가 잃음, 블록이 사라짐, 외부 사용, 요청 실패, 잔고 부족, 수수료 상한에 막힘)
- **논스 타임라인**: 지갑마다 다음 논스, 체인 논스, 대기 수, 임대 주인과 세대 번호. 논스 하나가 칸 하나이고 색은 상태입니다. 수수료를 올려 교체한 횟수와 0 ETH 채움이 칸에 표시됩니다. 칸을 누르면 서명한 트랜잭션들(어느 것이 채굴됐는지)과 그 논스에 일어난 일이 시간순으로 나옵니다.
- **요청**: 상태별 목록, 지갑/논스에서 타임라인으로 이동, 취소(논스를 받은 요청은 0 ETH 채움으로 교체)

`-workers=false`로 띄우면 서명하지 않고 지정한 DB만 보여 줍니다. 시나리오나 부하 테스트 DB를 볼 때 씁니다.

```bash
make view DB=scenario_fee_spike   # 시나리오 DB는 scenario_<이름>, 마지막 부하 테스트는 load_run
```

## API

| 메서드 | 경로 | 설명 |
| --- | --- | --- |
| `POST` | `/v1/requests` | `{"idempotencyKey", "to", "value"(wei), "data"(0x), "gasLimit"(선택)}`. 새 요청은 202, 같은 키로 같은 요청을 다시 보내면 200, 같은 키로 다른 요청을 보내면 409입니다. `gasLimit`이 없으면 노드 추정값에 20%를 더해 쓰고, revert될 호출은 422로 거절합니다. `gasLimit`이 추정값보다 작아도 422입니다 |
| `GET` | `/v1/requests/{id}` | 상태(`queued`, `pending`, `confirmed`, `reverted`, `failed`, `cancelled`), 지갑, 논스, 시도한 트랜잭션 목록 |
| `POST` | `/v1/requests/{id}/cancel` | 대기 중이면 바로 `cancelled`(200). 논스를 받은 뒤라면 그 논스를 0 ETH 자기 전송으로 교체합니다(202). 원래 트랜잭션이 먼저 채굴되면 `confirmed`로 끝납니다 |
| `GET` | `/v1/signers` | 지갑별 다음 논스, 체인 논스, 잔고, 임대 주인과 세대 번호, 열린 슬롯 수 |
| `GET` | `/v1/signers/{address}/slots` | 최근 논스 슬롯과 시도들 (`before`, `limit`) |
| `GET` | `/v1/signers/{address}/slots/{nonce}` | 슬롯 하나와 그 타임라인 |
| `GET` | `/v1/requests` | 요청 목록 (`status`, `before`, `limit`) |
| `GET` | `/v1/overview` | 최신 블록, 상태·종류·이벤트별 건수, 인스턴스 |

`txHash`는 채굴되기 전까지 가장 최근 시도의 해시입니다. 막힌 트랜잭션을 교체하면 바뀔 수 있으므로, 호출자는 요청 ID로 상태를 조회해야 합니다.

## 동작 방식

```mermaid
flowchart LR
  C[호출자] -- POST /v1/requests --> Q[(requests: queued)]
  subgraph 인스턴스
    L[임대 루프] -- 지갑 몫만큼 임대 --> W1[지갑 워커]
  end
  W1 -- 꺼내면서 논스 배정 --> Q
  W1 -- 서명 후 attempts에 먼저 저장 --> DB[(nonce_slots / attempts)]
  W1 -- eth_sendRawTransaction --> N[노드]
  W1 -- 계정 논스 · 영수증 · 블록 해시 --> N
```

1. 인스턴스는 살아 있는 인스턴스 수로 지갑을 나눈 몫만큼 임대를 잡습니다. 임대를 잡을 때마다 세대 번호(epoch)가 올라갑니다. 이후의 모든 기록은 이 번호가 그대로인지 확인한 뒤에만 쓰입니다([ADR 0001](docs/decisions/0001-signer-leases-and-fencing.md)).
2. 지갑 워커는 대기 요청을 꺼내면서 논스를 줍니다. 카운터, 슬롯, 요청 상태가 한 DB 트랜잭션에서 함께 바뀝니다([ADR 0002](docs/decisions/0002-nonce-counter-in-postgres.md)).
3. 서명한 트랜잭션을 저장한 뒤에 보냅니다. 응답을 잃으면 같은 바이트를 다시 보냅니다. 노드의 "already known"은 성공으로 봅니다.
4. 체인의 계정 논스보다 작은 논스는 이미 어떤 트랜잭션이 썼다는 뜻입니다. 그런 슬롯만 영수증을 조회합니다. 정해진 깊이(기본 3블록)에 이르면 그 블록 해시가 아직 체인에 있는지 확인하고 확정합니다. 해시가 바뀌었으면 대기 상태로 되돌립니다.

## 막힌 논스 복구

논스 n이 들어가지 못하면 n+1부터 전부 기다립니다. 그래서 막힌 트랜잭션은 포기하지 않고, 같은 논스로 다른 트랜잭션을 써서 풉니다([ADR 0003](docs/decisions/0003-recovering-a-nonce.md)).

| 상황 | 처리 |
| --- | --- |
| 수수료가 낮아 줄 맨 앞에서 멈춤 | tip과 maxFee를 둘 다 10% 이상 올려 같은 논스로 교체 |
| 노드가 트랜잭션을 잃음 | 저장해 둔 서명 바이트를 그대로 다시 전송 |
| 응답만 잃음(노드는 받음) | 다시 보내면 "already known"이므로 성공으로 처리, 새 트랜잭션을 만들지 않음 |
| 요청이 불가능(잔고보다 큰 금액 등) | 요청을 `failed`로 닫고, 그 논스는 0 ETH 자기 전송으로 채움 |
| 지갑에 가스비가 없음 | 요청은 실패시키지 않고 배정을 멈춤. 돈이 들어오면 이어서 처리 |
| 키를 릴레이어 밖에서 씀 | 그 논스는 `external`로 닫고, 논스를 잃은 요청은 새 논스로 다시 보냄 |

1단계를 Anvil에서 돌리다가 실제로 만난 문제가 있습니다. 잔고보다 큰 금액의 요청이 논스를 받은 뒤 노드에서 거절됐고, 그 지갑의 뒤 논스가 모두 멈췄습니다. 지금은 이렇게 끝납니다.

```text
1 before    confirmed  nonce 0  ['original']
2 too-much  failed     nonce 1  ['original', 'fill']  Insufficient funds for gas * price + value
3 after     confirmed  nonce 2  ['original']
```

## 장애 시나리오

`make scenarios`는 릴레이어가 일하는 동안 로컬 Anvil을 일부러 망가뜨립니다. 시나리오마다 전용 DB와 지갑을 쓰고, 끝나면 불변식(빈칸·중복 없음, 체인 논스 일치)과 시나리오별 기대 결과를 확인해 리포트를 남깁니다. 하나만 돌릴 때는 `make scenario-reorg`처럼 이름을 붙입니다.

| 시나리오 | 일으키는 것 | 결과 |
| --- | --- | --- |
| [fee-spike](docs/scenarios/fee-spike.md) | mempool에 20건이 있을 때 base fee를 100 gwei로 | 20건 모두 수수료를 올린 교체본으로 채굴 |
| [dropped](docs/scenarios/dropped.md) | `anvil_dropAllTransactions`로 mempool 비움 | 새로 서명하지 않고 저장한 바이트로 재전송, 교체 0건 |
| [reorg](docs/scenarios/reorg.md) | 채굴 직후 최근 3블록을 빈 블록으로 교체 | 다음 라운드(1초 안)에 감지, 다시 포함된 뒤 확정 |
| [external](docs/scenarios/external.md) | 같은 키로 릴레이어 밖에서 두 논스 사용 | 논스를 잃은 요청은 새 논스로 확정, 카운터는 체인에 맞춤 |
| [rpc-faults](docs/scenarios/rpc-faults.md) | 프록시가 전송 20% 버림, 20% 응답 잃음, 8초 정전 | 150건 모두 확정, 서명은 요청당 한 번 |
| [unfunded](docs/scenarios/unfunded.md) | 운영 중 지갑 잔고를 0으로 | 실패 0건, 배정 중단 후 입금되자 재개 |
| [refused](docs/scenarios/refused.md) | 잔고보다 큰 금액의 요청 | 그 요청만 실패, 논스는 0 ETH 전송으로 채움 |

리포트에는 진행 순서, 숫자, 그리고 가장 일이 많았던 논스의 타임라인이 들어 있습니다. 예를 들어 fee-spike의 한 논스는 이렇게 흘러갑니다. 2 gwei로 서명했고, base fee가 뛰자 Anvil이 pool에서 지웠습니다. 릴레이어는 유실을 감지해 다시 보냈고, 노드가 `max fee per gas less than block base fee`로 거절하자 176 gwei짜리 교체본을 냈습니다. 그 교체본이 채굴됐습니다.

시나리오를 돌리면서 고친 것들은 [ADR 0003](docs/decisions/0003-recovering-a-nonce.md#anvil-시나리오를-돌리면서-바꾼-것)에 적었습니다.

## 부하 테스트

`make load`는 relayer 프로세스 3개를 띄우고, HTTP API로 일정한 속도로 요청을 넣습니다. 20초에 relayer-2를 SIGKILL하고 40초에 다시 띄웁니다. 끝나면 처리량, 지연 백분위, 5초 구간별 흐름, 불변식을 리포트로 남깁니다. 블록은 2초마다 만들어집니다.

| 실행 | 이론 상한 | 평균 처리량 | 논스 배정 대기 p50 / p95 | 확정까지 p95 | 서명 |
| --- | ---: | ---: | ---: | ---: | --- |
| [지갑 5개, 초당 30건](docs/load/5signers-30rps.md) | 초당 40건 | 초당 27.4건 | 0.1초 / 0.3초 | 6.4초 | 1,800건 = 요청 수 |
| [지갑 5개, 초당 60건](docs/load/5signers-60rps.md) | 초당 40건 | 초당 37.2건 | 15.9초 / 29.3초 | 35.1초 | 3,600건 = 요청 수 |
| [지갑 10개, 초당 60건](docs/load/10signers-60rps.md) | 초당 80건 | 초당 54.7건 | 0.1초 / 0.2초 | 6.1초 | 3,600건 = 요청 수 |

처리량을 정하는 것은 DB나 인스턴스 수가 아니라 `지갑 수 × 지갑당 in-flight(16) ÷ 블록 시간`입니다. 지갑 5개에 초당 60건을 넣으면 블록마다 정확히 80건이 들어가고 나머지는 대기열에 쌓입니다. 지갑을 10개로 늘리면 같은 부하에서 대기가 0.1초로 돌아옵니다([ADR 0004](docs/decisions/0004-throughput-scales-with-signers.md)).

세 실행 모두 접수한 요청이 전부 확정됐고, 지갑마다 체인의 논스와 릴레이어의 다음 논스가 같았습니다. 죽은 인스턴스로 가던 요청 200~400건은 같은 멱등키로 다른 인스턴스에 다시 보냈는데, 중복은 생기지 않았습니다.

## Sepolia

암호화한 keystore 지갑 3개로 Sepolia에서 두 가지를 돌렸습니다. 결과와 트랜잭션 링크는 [docs/sepolia.md](docs/sepolia.md)에 있습니다.

- **부하 테스트**: relayer 3개에 초당 2건씩 40초 동안 요청을 넣고, 중간에 하나를 SIGKILL했습니다. 80건이 모두 확정됐고 지갑마다 논스 빈칸·중복이 없었습니다. 죽은 relayer의 지갑은 8초 뒤 임대가 만료되자 다른 relayer가 이어받아, 체인의 다음 논스부터 계속 배정했습니다([리포트](docs/sepolia/sepolia-load.md)).
- **수수료 상한**: 상한을 base fee의 절반으로 걸자 트랜잭션 3건이 블록에 들어가지 못했고, 교체도 상한에 막혀 `bump_capped`를 남겼습니다. 상한 없이 다시 띄우자 같은 논스로 교체본이 나가 확정됐습니다.

![수수료 상한에 막혔다가 교체된 논스](docs/images/console-fee-cap.webp)

Sepolia에서 처음 드러난 것도 있습니다. 새 계정을 만드는 송금은 21000 가스로 부족해서 첫 부하 테스트 80건이 모두 reverted였습니다. 동시에 시작한 relayer들이 지갑을 등록하다 label UNIQUE 충돌로 죽는 경쟁 조건도 찾아 고쳤습니다.

```bash
read -r -s KEYSTORE_PASSWORD && export KEYSTORE_PASSWORD
make sepolia-signers   # 주소만 출력. 각 주소에 Sepolia ETH를 조금 보냅니다
make sepolia-load
make sepolia-fee-cap
unset KEYSTORE_PASSWORD
```

키는 저장소 밖(`~/.nonce-relayer/sepolia-keystore`)에 go-ethereum keystore 형식으로 암호화해 둡니다. 비밀번호는 `KEYSTORE_PASSWORD` 환경변수로만 받고, 명령줄 인자나 로그에는 남기지 않습니다.

## 데이터 모델

| 테이블 | 내용 |
| --- | --- |
| `signers` | 서명 지갑, 다음에 내줄 논스, 임대 주인·만료 시각·세대 번호 |
| `instances` | 살아 있는 인스턴스. 지갑을 나눌 때 쓴다 |
| `requests` | 호출자가 보낸 요청. 지갑과 논스는 꺼낼 때 정해진다 |
| `nonce_slots` | 내준 논스 하나당 한 행: `assigned` → `broadcast` → `mined` → `confirmed`. 릴레이어 밖에서 쓰인 논스는 `external` |
| `attempts` | 논스 하나에 서명한 트랜잭션들(`original`, `replacement`, `fill`). 마지막 전송 결과도 남는다 |
| `slot_events` | 논스별로 일어난 일의 순서. 어느 인스턴스가 했는지도 남는다 |

`make check`(`relayerctl check`)는 다음을 검사합니다.

- 지갑마다 슬롯 번호가 빈칸 없이 이어지는가
- 진행 중이거나 끝난 요청에 슬롯이 있는가
- 채굴된 해시가 우리가 서명한 시도 중 하나인가
- 열린 슬롯이 없을 때 체인의 논스와 다음 논스가 같은가

## 테스트

`make test`는 Postgres와 go-ethereum의 인메모리 체인으로 다음을 확인합니다.

- 인스턴스 3개, 지갑 5개, 요청 300건에서 빈칸과 중복이 없다
- 모든 지갑을 쥔 인스턴스가 임대를 놓지 않고 죽으면, 남은 인스턴스가 만료 후 모두 이어받아 끝까지 처리한다
- 임대를 잃은 인스턴스는 논스 배정, 시도 저장, 임대 연장이 모두 거절된다
- 같은 멱등키로 다른 요청을 보내면 거절된다
- 인스턴스 3개가 동시에 마이그레이션해도 충돌하지 않는다
- 여러 인스턴스가 같은 지갑을 동시에 등록해도 충돌하지 않는다
- 위 복구 표의 상황마다 장애 주입 래퍼로 재현한다. 래퍼는 수수료를 낮게 속이고, 전송을 삼키고, 응답을 잃고, 키로 직접 트랜잭션을 보낸다. 끝난 뒤 매번 빈칸 없음과 체인 논스 일치를 검사한다
