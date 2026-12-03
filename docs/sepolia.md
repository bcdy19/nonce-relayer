# Sepolia에서 돌려 본 결과

로컬 Anvil에서 확인한 동작을 공개 테스트넷에서도 확인했습니다. 실행일은 2026-12-03입니다.

- 체인: Sepolia (chain id 11155111)
- RPC: 공개 노드 `https://ethereum-sepolia-rpc.publicnode.com`
- 서명 지갑 3개: `relayerctl new-signers`로 만든 go-ethereum keystore(암호화)입니다. 비밀번호는 `KEYSTORE_PASSWORD` 환경변수로만 넘겼습니다.

| 지갑 | 주소 |
| --- | --- |
| signer-1 | [0x6Bb0B37637f0B21e4B4cCd955408A2280E81c2E0](https://sepolia.etherscan.io/address/0x6Bb0B37637f0B21e4B4cCd955408A2280E81c2E0) |
| signer-2 | [0x2F6A23Dce7B73714917Fd26e27E1CF0df475dEf3](https://sepolia.etherscan.io/address/0x2F6A23Dce7B73714917Fd26e27E1CF0df475dEf3) |
| signer-3 | [0x8294C49FA53CfE591fdA7F9E927BBcC731cCe4e0](https://sepolia.etherscan.io/address/0x8294C49FA53CfE591fdA7F9E927BBcC731cCe4e0) |

## 1. 수수료 상한 때문에 교체하지 못한 트랜잭션

`make sepolia-fee-cap` ([scripts/sepolia-fee-cap.sh](../scripts/sepolia-fee-cap.sh))

운영자가 정한 수수료 상한(`-max-fee-gwei`)이 체인 시세보다 낮으면 어떻게 되는지 확인했습니다.

1. 당시 base fee는 약 80 wei였습니다. 상한을 그 절반인 40 wei로 걸고 relayer를 띄운 뒤, `0x…dEaD`로 1 wei 송금 3건을 보냈습니다.
2. 3건은 maxFeePerGas 40 wei로 서명됐습니다. base fee보다 낮아 노드의 txpool에만 머물고 블록에는 들어가지 않았습니다.
3. 30초(`-stuck-after`)가 지나자 relayer가 교체를 시도했습니다. 교체하려면 최소 10% 올린 44 wei가 필요한데, 상한이 40 wei라 서명하지 않았습니다. 대신 지갑마다 `bump_capped {"cap":"40","needed":"44"}` 이벤트를 남겼습니다.
4. relayer를 내리고 상한 없이 다시 띄웠습니다. 새 프로세스는 DB에 저장된 서명 트랜잭션을 그대로 다시 보냈고, 노드는 `already known`이라고 답했습니다. 30초 뒤에는 같은 논스로 maxFeePerGas 141 wei짜리 교체 트랜잭션에 서명했습니다.
5. 교체 3건은 블록 12261648에 들어갔고, 3블록 뒤 확정됐습니다. 처음 40 wei 트랜잭션은 같은 논스가 쓰였으므로 체인에 남지 않습니다.

| 요청 | 지갑 / 논스 | 처음 서명 (40 wei) | 교체 (141 wei, 채굴) |
| --- | --- | --- | --- |
| #1 | signer-2 / 25 | [0xed297d4b…dfa2](https://sepolia.etherscan.io/tx/0xed297d4ba314fe7d0102c91dff188261bbf5563cfe8db8f52eeefa455703dfa2) | [0xbac0620a…b779](https://sepolia.etherscan.io/tx/0xbac0620aad74d04ac3e5c6133285afa70f9c52cb021c4a82e4d474e1e352b779) |
| #2 | signer-1 / 28 | [0xa3c42730…5236](https://sepolia.etherscan.io/tx/0xa3c42730364e366afc5097ed7e64d77d40f7c1392eba581fe1664b9298b45236) | [0xcb6035e1…311f](https://sepolia.etherscan.io/tx/0xcb6035e185e9b1446a526085eb887c48e611d28972e3314dd66f992d412d311f) |
| #3 | signer-3 / 27 | [0xeaa0e012…df7a](https://sepolia.etherscan.io/tx/0xeaa0e012471895aa7c58b9668d3b455a6bd8b9092accd1dc6ae4e5cc3710df7a) | [0xa18dd7c1…35ca](https://sepolia.etherscan.io/tx/0xa18dd7c10ff0bb52baafeeb38a4256818d53f7d8ff14c9dc7f1b16c6e8a235ca) |

처음 서명한 트랜잭션은 채굴되지 않았습니다. 서명 내용과 해시는 relayer DB의 `attempts` 테이블에 있습니다.

콘솔에서 본 signer-3의 논스 27입니다. 40 wei 원본이 상한에 막혔고, 상한을 푼 relayer가 141 wei 교체본을 내서 채굴됐습니다.

![signer-3 논스 27: 수수료 상한에 막혔다가 교체](images/console-fee-cap.webp)

타임라인 (KST, `slot_events`):

| 시각 | 인스턴스 | 일어난 일 |
| --- | --- | --- |
| 16:05:31 | capped | 3건 논스 배정 (signer-1 28, signer-2 25, signer-3 27) |
| 16:05:32 | capped | 3건 서명·전송, maxFee 40 wei |
| 16:06:02 | capped | `bump_capped` 3건: 상한 40 wei, 필요 44 wei |
| 16:06:22 | uncapped | 상한 없이 다시 시작. 임대 세대 2로 지갑 3개 인수, 저장된 트랜잭션 재전송 (`already known`) |
| 16:06:59 | uncapped | 교체 3건 서명, maxFee 141 wei |
| 16:07:25 | uncapped | 블록 12261648에 포함 |
| 16:07:43 | uncapped | 3블록 확정 |

## 2. 부하 테스트

`make sepolia-load`. 전체 리포트는 [sepolia/sepolia-load.md](sepolia/sepolia-load.md)에 있습니다.

relayer 3개가 같은 DB와 지갑 3개를 나눠 쓰고, 초당 2건씩 40초 동안 요청을 받았습니다. 15초에 relayer-2를 SIGKILL하고 30초에 다시 띄웠습니다. 공개 RPC에 무리를 주지 않으려고 요청 속도는 낮게 잡았습니다. 처리량 한계는 Anvil 부하 테스트([docs/load](load/))에서 확인했습니다.

| 항목 | 값 |
| --- | --- |
| 결과 | 80건 접수, 80건 확정. 지갑마다 논스 빈칸·중복 없음 |
| 서명 | 80건 (교체·재서명 없음) |
| 접수 → 블록 포함 | p50 12.1초, p95 24.3초 |
| 접수 → 확정(3블록) | p50 55.5초, p95 72.2초 |
| 블록 | 80건이 블록 12261903~12261905 세 개에 들어감. 그 사이 빈 슬롯이 있어 평균 블록 간격 16.8초 |
| 429 | 0번 (`-poll 2s`) |

relayer-2가 죽었을 때 일어난 일 (KST):

| 시각 | 일어난 일 |
| --- | --- |
| 17:04:24 | 3개가 동시에 시작. relayer-2가 먼저 지갑 2개를 잡았다가, 다른 인스턴스의 heartbeat를 보고 3초 뒤 하나를 내놓음 (공정 몫 = 지갑 3 ÷ 인스턴스 3) |
| 17:04:44 | relayer-2가 signer-2에 마지막으로 배정한 논스 34. 26~34번 9건을 서명·전송 |
| 17:04:46 | relayer-2 SIGKILL |
| 17:04:54 | 임대가 만료되자 relayer-1이 signer-2를 세대 2로 인수. 체인의 pending 논스(35)와 DB의 다음 논스(35)가 같아서 35번부터 이어서 배정 |
| 17:05:02 | relayer-2 다시 시작 |
| 17:05:04 | relayer-1이 몫을 넘긴 signer-1을 내놓고, relayer-2가 17:05:06에 세대 2로 가져감 |

relayer-2가 죽기 전에 보낸 트랜잭션은 이미 노드 txpool에 들어가 있었습니다. 그래서 인수한 쪽이 다시 보낼 필요가 없었고, 그대로 채굴됐습니다.

- 죽기 전 마지막 건(signer-2 / 34): [0xc5ebfa3d…f137](https://sepolia.etherscan.io/tx/0xc5ebfa3de12c500fdbeb2b50e718ebd25a7e92c94886fc02d7de2c272becf137), 블록 12261904
- 인수 후 첫 건(signer-2 / 35): [0xc08ffe36…6376](https://sepolia.etherscan.io/tx/0xc08ffe3681868b3627274d2a5457f4af5219f555f3cb24efc89288d010ad6376), 블록 12261905

리포트의 평균 처리량(초당 0.9건)은 요청을 보낸 40초에, 마지막 3블록 확정을 기다린 시간까지 나눈 값입니다. 처리 능력의 한계를 뜻하지 않습니다.

## 3. 처음 돌렸을 때 80건이 모두 reverted

처음 `make sepolia-load`를 돌렸을 때 접수한 80건이 모두 블록에 들어갔지만, 전부 `status 0`(reverted)이었습니다.
예: [0x303373f0…851b](https://sepolia.etherscan.io/tx/0x303373f0c2d2d38552df2c062068e6ff24436fdaebdc5f428572c6581ea5851b) (블록 12261634, gasUsed 21000).

부하 테스트는 요청마다 다른 새 주소(`0x…10ad0000 + i`)로 1 wei를 gasLimit 21000에 보냈습니다. Anvil에서는 이 방식으로 문제가 없었습니다. 그러나 지금 Sepolia는 새 계정을 만드는 송금에 훨씬 많은 가스를 받습니다. 같은 지갑에서 `eth_estimateGas`로 확인한 값입니다.

| 송금 | 필요한 가스 |
| --- | ---: |
| 아무 거래도 없던 주소로 1 wei | 207,391 |
| 이미 있는 주소(`0x…dEaD`)로 1 wei | 21,000 |
| 0 wei | 15,000 |

relayer 쪽 동작에는 문제가 없었습니다.

- 80건 모두 영수증의 status를 보고 `reverted`로 정산했습니다.
- 지갑마다 논스에 빈칸이나 중복이 없었고, 체인의 논스와 relayer의 다음 논스가 같았습니다.
- 실패한 트랜잭션도 논스를 소비하므로, 뒤에 이어진 트랜잭션은 막히지 않았습니다.

고친 것은 테스트 도구 쪽입니다.

- `loadtest`에 `-to` 옵션을 넣었습니다. `make sepolia-load`는 모든 송금을 `0x…dEaD`로 보냅니다.
- 리포트가 확정(`confirmed`)된 요청만 집계하던 문제를 고쳤습니다. 그래서 전부 reverted면 처리량이 NaN, 지연이 0으로 나왔습니다. 이제 블록에 들어가 정산된 요청은 reverted도 지연에 포함합니다.

relayer API도 고쳤습니다. API는 `gasLimit`이 없으면 노드 추정값에 20%를 더해 쓰지만, 직접 준 값은 21000 이상인지만 봤습니다. 그래서 21000은 통과하고, 실제로 필요한 207,391은 확인하지 않았습니다. 반대로 Sepolia에서 0 ETH 호출은 15,000이면 되는데, 추정값에 여유를 더한 18,000이 "21000 미만"으로 거절됐습니다. 이제 고정 하한 대신 노드 추정값을 하한으로 씁니다. 추정보다 작은 `gasLimit`은 422로 거절하므로, 이번 80건은 접수 단계에서 막힙니다.

## 4. 공개 RPC의 요청 제한

relayer 워커는 기본 200ms마다 지갑 상태를 봅니다. Anvil에서는 괜찮지만, 공개 노드에서는 `429 Too Many Requests`가 자주 돌아왔습니다. 수수료 상한 시연의 두 번째 relayer 로그에만 28번 찍혔습니다.

429가 나도 그 라운드만 건너뛰고 다음 라운드에 다시 봅니다. 그래서 결과가 틀어지지는 않았지만, 교체 서명이 몇 초씩 늦어졌습니다. Sepolia 블록 간격이 12초이므로, Sepolia용 명령(`sepolia-load`, `sepolia-fee-cap`, `relayer-sepolia`)은 `-poll 2s`로 돌립니다.

## 5. 동시에 시작한 relayer가 지갑 등록에서 죽음

부하 테스트를 다시 돌렸을 때, relayer 하나가 시작하자마자 아래 에러로 종료됐습니다.

```
duplicate key value violates unique constraint "signers_label_key"
```

relayer는 시작할 때 keystore의 지갑을 `INSERT … ON CONFLICT (address) DO NOTHING`으로 등록합니다. 여러 트랜잭션이 같은 행을 동시에 넣으면, PostgreSQL은 충돌 대상으로 지정한 인덱스(address)만 처리합니다. 그보다 label UNIQUE 인덱스에서 먼저 부딪히면 에러가 그대로 올라옵니다.

Anvil에서는 개발용 지갑을 충전하는 시간이 프로세스마다 달라 등록 시점이 어긋났습니다. Sepolia에서는 keystore 잠금 해제(scrypt)에 걸리는 시간이 같아서, 세 프로세스가 정확히 같은 순간에 등록했습니다.

충돌 대상을 빼고(`ON CONFLICT DO NOTHING`) 모든 UNIQUE 충돌을 넘기게 했습니다. 등록 뒤에는 주소로 다시 조회합니다. label만 같고 주소가 다른 경우는 진짜 설정 오류이므로 에러로 남깁니다. 8개가 동시에 같은 지갑을 등록하는 테스트(`TestAddSignerConcurrently`)를 넣었고, 고치기 전 코드에서 같은 에러가 나는 것을 확인했습니다.

같은 때 부하 테스트 도구도 고쳤습니다. 비밀번호가 틀리면 relayer 3개가 조용히 종료되고, 부하 테스트는 30초 기다린 뒤 `timed out`만 출력했습니다. 이제는 시작 전에 keystore를 직접 열어 보고 바로 실패합니다. relayer가 응답하지 않을 때도 그 relayer 로그의 마지막 줄을 같이 보여 줍니다.

## 다시 돌리는 법

```bash
make up
read -r -s KEYSTORE_PASSWORD && export KEYSTORE_PASSWORD
make sepolia-signers      # 처음 한 번. 주소만 출력됩니다
make sepolia-balances     # 각 주소에 Sepolia ETH를 조금 보낸 뒤 확인
make sepolia-load
make sepolia-fee-cap
unset KEYSTORE_PASSWORD
```

keystore 위치는 make 변수 `KEYSTORE_DIR`(기본 `~/.nonce-relayer/sepolia-keystore`), RPC는 `SEPOLIA_RPC_URL`입니다. 트랜잭션 표는 아래 명령으로 다시 뽑습니다.

```bash
go run ./cmd/relayerctl txs -db 'postgres://relayer:relayer@127.0.0.1:54349/sepolia_fee_cap?sslmode=disable' -explorer https://sepolia.etherscan.io
```
