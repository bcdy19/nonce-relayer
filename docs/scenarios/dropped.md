# dropped: 노드가 mempool을 비운다

10건이 mempool에 들어간 직후 `anvil_dropAllTransactions`로 전부 지운다. 노드 재시작이나 mempool 정리로 트랜잭션이 사라진 상황이다. 릴레이어가 이를 알아채고 저장해 둔 서명 바이트를 그대로 다시 보내야 한다. 수수료를 올릴 필요는 없다.

- 결과: **통과**
- 실행: `make scenario-dropped` (2026-12-03 11:02, 로컬 Anvil, 지갑 1개, 요청 10건)
- 모두 끝날 때까지: 10.7초

## 진행

| 시각 | 한 일 |
| --- | --- |
| 0.3s | 블록 생성을 멈추고 10건 전송. mempool pending 10건 |
| 0.3s | anvil_dropAllTransactions로 mempool 비움. pending 0건 |
| 0.3s | 블록 생성 재개 |
| 10.7s | 모든 요청 정산 |

## 확인한 것

- ✅ 노드가 잃은 트랜잭션을 알아챔 (dropped 이벤트 1건)
- ✅ 새로 서명하지 않고 저장한 바이트를 다시 보냄 (서명 10건 = 요청 10건, 교체 0건)
- ✅ 불변식: 지갑마다 논스 빈칸·중복 없음, 체인의 논스 = 릴레이어의 다음 논스

## 숫자

| 항목 | 값 |
| --- | --- |
| 요청 상태 | confirmed 10 |
| 서명한 트랜잭션 | original 10 |
| 타임라인 이벤트 | assigned 10, confirmed 10, dropped 1, mined 10, sent 20, signed 10 |

## 가장 긴 타임라인: signer-1 / nonce 0

| 시각 | 이벤트 | 내용 |
| --- | --- | --- |
| 100ms | `assigned` | {"epoch": 1, "request": 1} |
| 100ms | `signed` | {"tx": "0xcf9449212c4877d50e18781c28101dac4f29d25b3c587244320d3cb1cf01afb6", "tip": "1000000000", "kind": "original", "maxFee": "2172363282"} |
| 100ms | `sent` | {"tx": "0xcf9449212c4877d50e18781c28101dac4f29d25b3c587244320d3cb1cf01afb6", "result": "accepted"} |
| 4.3s | `dropped` | {"tx": "0xcf9449212c4877d50e18781c28101dac4f29d25b3c587244320d3cb1cf01afb6"} |
| 4.3s | `sent` | {"tx": "0xcf9449212c4877d50e18781c28101dac4f29d25b3c587244320d3cb1cf01afb6", "result": "accepted"} |
| 4.5s | `mined` | {"tx": "0xcf9449212c4877d50e18781c28101dac4f29d25b3c587244320d3cb1cf01afb6", "block": 21, "status": 1} |
| 8.5s | `confirmed` | {"tx": "0xcf9449212c4877d50e18781c28101dac4f29d25b3c587244320d3cb1cf01afb6", "kind": "original", "block": 21} |
