# unfunded: 지갑 잔고가 0이 된다

운영 중 지갑의 ETH가 바닥난다. 요청에는 잘못이 없으므로 실패시키지 않고, 새 논스 배정을 멈춘 채 입금을 기다린다. 입금되면 이어서 처리해야 한다.

- 결과: **통과**
- 실행: `make scenario-unfunded` (2026-12-03 17:08, 로컬 Anvil, 지갑 1개, 요청 8건)
- 모두 끝날 때까지: 15.7초

## 진행

| 시각 | 한 일 |
| --- | --- |
| 5.7s | 3건 확정 후 지갑 잔고를 0으로 (anvil_setBalance) |
| 5.7s | 5건 전송 |
| 10.1s | 잔고 없음 감지 후 4초: 실패 0건, 논스를 받은 요청 1건, 대기 4건 |
| 10.1s | 지갑에 10 ETH 입금 |
| 15.7s | 모든 요청 정산 |

## 확인한 것

- ✅ 잔고가 없는 동안 실패 0건, 더 이상 논스를 내주지 않음 (논스를 받은 요청 1건)
- ✅ 입금 뒤 5건 모두 확정
- ✅ 불변식: 지갑마다 논스 빈칸·중복 없음, 체인의 논스 = 릴레이어의 다음 논스

## 숫자

| 항목 | 값 |
| --- | --- |
| 요청 상태 | confirmed 8 |
| 서명한 트랜잭션 | original 8, replacement 1 |
| 타임라인 이벤트 | assigned 8, confirmed 8, mined 8, sent 10, signed 9, signer_unfunded 1 |

## 가장 긴 타임라인: signer-1 / nonce 19

| 시각 | 이벤트 | 내용 |
| --- | --- | --- |
| 5.8s | `assigned` | {"epoch": 1, "request": 4} |
| 5.8s | `signed` | {"tx": "0x2b0caebe1a075e40f008761b0769f74451b33e2f40e7d15fa91bd9b711ca4f06", "tip": "1000000000", "kind": "original", "maxFee": "1785863046"} |
| 5.8s | `sent` | {"tx": "0x2b0caebe1a075e40f008761b0769f74451b33e2f40e7d15fa91bd9b711ca4f06", "error": "Insufficient funds for gas * price + value", "result": "rejected"} |
| 6s | `signer_unfunded` | {"needed": "37503123966000", "balance": "0"} |
| 10.2s | `sent` | {"tx": "0x2b0caebe1a075e40f008761b0769f74451b33e2f40e7d15fa91bd9b711ca4f06", "result": "accepted"} |
| 10.4s | `signed` | {"tx": "0x6e62f95101fd66675a2e21d128fb61fe83085f37145eef60bb3ff3c59f9ceb38", "tip": "1100000000", "kind": "replacement", "maxFee": "1964449351"} |
| 10.4s | `sent` | {"tx": "0x6e62f95101fd66675a2e21d128fb61fe83085f37145eef60bb3ff3c59f9ceb38", "result": "accepted"} |
| 11.6s | `mined` | {"tx": "0x6e62f95101fd66675a2e21d128fb61fe83085f37145eef60bb3ff3c59f9ceb38", "block": 10975, "status": 1} |
| 15.6s | `confirmed` | {"tx": "0x6e62f95101fd66675a2e21d128fb61fe83085f37145eef60bb3ff3c59f9ceb38", "kind": "replacement", "block": 10975} |
