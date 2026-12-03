# refused: 지갑 잔고보다 큰 금액의 요청

1단계에서 실제로 만난 문제다. 잔고(1 ETH)보다 큰 5 ETH 전송 요청이 논스를 받은 뒤 노드에서 거절된다. 그 논스가 비면 뒤의 요청이 모두 멈춘다. 요청은 실패로 닫고, 논스는 0 ETH 자기 전송으로 채워야 한다.

- 결과: **통과**
- 실행: `make scenario-refused` (2026-12-03 17:08, 로컬 Anvil, 지갑 1개, 요청 3건)
- 모두 끝날 때까지: 6.0초

## 진행

| 시각 | 한 일 |
| --- | --- |
| 0.3s | 잔고 1 ETH 지갑으로 3건 전송: 1 wei, 5 ETH, 1 wei |
| 6.0s | 모든 요청 정산 |

## 확인한 것

- ✅ 5 ETH 요청은 failed (Insufficient funds for gas * price + value), 그 논스 7는 0 ETH 자기 전송으로 채워짐
- ✅ 앞뒤 요청은 확정 (논스 6, 8)
- ✅ 불변식: 지갑마다 논스 빈칸·중복 없음, 체인의 논스 = 릴레이어의 다음 논스

## 숫자

| 항목 | 값 |
| --- | --- |
| 요청 상태 | confirmed 2, failed 1 |
| 서명한 트랜잭션 | fill 1, original 3 |
| 타임라인 이벤트 | assigned 3, confirmed 3, mined 3, request_failed 1, sent 4, signed 4 |

## 가장 긴 타임라인: signer-1 / nonce 7

| 시각 | 이벤트 | 내용 |
| --- | --- | --- |
| 300ms | `assigned` | {"epoch": 1, "request": 2} |
| 300ms | `signed` | {"tx": "0x049b69b708484d305cc91215470ed4b2b2cf54b9f66dd434fff110bb0ad529d3", "tip": "1000000000", "kind": "original", "maxFee": "2172363282"} |
| 300ms | `sent` | {"tx": "0x049b69b708484d305cc91215470ed4b2b2cf54b9f66dd434fff110bb0ad529d3", "error": "Insufficient funds for gas * price + value", "result": "rejected"} |
| 500ms | `request_failed` | {"error": "Insufficient funds for gas * price + value", "request": 2} |
| 500ms | `signed` | {"tx": "0x28a9013fe67b7dea167dd94db253667e22ab869d66cbbed0688ddf8a0ca4cbf4", "tip": "1100000000", "kind": "fill", "maxFee": "2389599611"} |
| 500ms | `sent` | {"tx": "0x28a9013fe67b7dea167dd94db253667e22ab869d66cbbed0688ddf8a0ca4cbf4", "result": "accepted"} |
| 1.9s | `mined` | {"tx": "0x28a9013fe67b7dea167dd94db253667e22ab869d66cbbed0688ddf8a0ca4cbf4", "block": 10962, "status": 1} |
| 5.9s | `confirmed` | {"tx": "0x28a9013fe67b7dea167dd94db253667e22ab869d66cbbed0688ddf8a0ca4cbf4", "kind": "fill", "block": 10962} |
