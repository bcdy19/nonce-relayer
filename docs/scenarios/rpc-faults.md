# rpc-faults: 전송의 20%가 노드에 닿지 않고, 20%는 응답을 잃고, 노드가 8초간 사라진다

인스턴스 2개가 장애 주입 프록시를 거쳐 노드와 통신한다. 노드에 닿지 않은 전송과 응답만 잃은 전송은 릴레이어에게 똑같이 타임아웃으로 보인다. 두 경우 모두 논스를 건너뛰지 않고, 같은 요청을 두 번 서명하지도 않아야 한다.

- 결과: **통과**
- 실행: `make scenario-rpc-faults` (2026-12-03 11:02, 로컬 Anvil, 지갑 3개, 요청 150건)
- 모두 끝날 때까지: 44.3초

## 진행

| 시각 | 한 일 |
| --- | --- |
| 0.1s | 인스턴스 2개 시작. 프록시: 전송 20% 버림, 20% 응답 잃음, 모든 호출 20ms 지연 |
| 0.2s | 150건 전송 |
| 6.2s | 노드 정전: 8초간 모든 RPC 호출에 503 |
| 14.2s | 노드 복구 (전송 장애 주입은 계속) |
| 44.3s | 모든 요청 정산 |

## 확인한 것

- ✅ 장애가 실제로 일어남 (버린 전송 42, 잃은 응답 52)
- ✅ 요청마다 서명은 한 번 (original 150건 = 요청 150건)
- ✅ 불변식: 지갑마다 논스 빈칸·중복 없음, 체인의 논스 = 릴레이어의 다음 논스

## 숫자

| 항목 | 값 |
| --- | --- |
| 요청 상태 | confirmed 150 |
| 서명한 트랜잭션 | original 150 |
| 타임라인 이벤트 | assigned 150, confirmed 150, dropped 12, mined 150, sent 283, signed 150 |
| RPC 장애 주입 | 호출 1725, 전송 283 중 버림 42 · 응답 잃음 52, 정전 중 거절 123 |

## 가장 긴 타임라인: signer-3 / nonce 60

| 시각 | 이벤트 | 내용 |
| --- | --- | --- |
| 26.7s | `assigned` | {"epoch": 1, "request": 148} |
| 26.7s | `signed` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445", "tip": "1000000000", "kind": "original", "maxFee": "1210695948"} |
| 26.7s | `sent` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445", "error": "504 Gateway Timeout: gateway timeout (injected: request dropped)\n", "result": "unknown"} |
| 30.8s | `dropped` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445"} |
| 30.8s | `sent` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445", "error": "504 Gateway Timeout: gateway timeout (injected: request dropped)\n", "result": "unknown"} |
| 35s | `dropped` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445"} |
| 35s | `sent` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445", "error": "504 Gateway Timeout: gateway timeout (injected: request dropped)\n", "result": "unknown"} |
| 39.2s | `dropped` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445"} |
| 39.2s | `sent` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445", "result": "accepted"} |
| 40.2s | `mined` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445", "block": 80, "status": 1} |
| 44.2s | `confirmed` | {"tx": "0x6a2e345e634c5cdd880d307ce8545b7222277b61d981fd85789391870cac8445", "kind": "original", "block": 80} |
