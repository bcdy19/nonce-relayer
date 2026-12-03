# reorg: 채굴된 트랜잭션이 든 블록이 사라진다

트랜잭션이 블록에 들어갔지만 아직 확정 깊이(8블록)에 이르기 전에, 최근 3블록을 빈 블록으로 바꾼다(`anvil_reorg`). 블록이 사라지면 계정 논스가 내려가므로, 릴레이어는 다음 라운드에 그 트랜잭션을 대기로 되돌려야 한다. 다시 블록에 들어가고, 확정 직전의 블록 해시 비교까지 통과해야 확정한다.

- 결과: **통과**
- 실행: `make scenario-reorg` (2026-12-03 11:04, 로컬 Anvil, 지갑 1개, 요청 12건)
- 모두 끝날 때까지: 21.7초

## 진행

| 시각 | 한 일 |
| --- | --- |
| 1.6s | 12건 전송. 12건이 블록에 들어감(확정 깊이 8블록 전), 최신 블록 123 |
| 1.6s | anvil_reorg: 최근 3블록(121~123)을 빈 블록으로 교체 |
| 21.7s | 모든 요청 정산 |

## 확인한 것

- ✅ 블록이 사라진 트랜잭션을 확정 전에 대기로 되돌림 (reorged 12건)
- ✅ 불변식: 지갑마다 논스 빈칸·중복 없음, 체인의 논스 = 릴레이어의 다음 논스

## 숫자

| 항목 | 값 |
| --- | --- |
| 요청 상태 | confirmed 12 |
| 서명한 트랜잭션 | original 12 |
| 타임라인 이벤트 | assigned 12, confirmed 12, dropped 1, mined 24, reorged 12, sent 24, signed 12 |

## 가장 긴 타임라인: signer-1 / nonce 12

| 시각 | 이벤트 | 내용 |
| --- | --- | --- |
| 400ms | `assigned` | {"epoch": 1, "request": 1} |
| 400ms | `signed` | {"tx": "0x675dbf6f5dd615d05e20df03b07d6c2230bcdb2baf0a8b46d2eea6d89d6aebec", "tip": "1000000000", "kind": "original", "maxFee": "2172363282"} |
| 400ms | `sent` | {"tx": "0x675dbf6f5dd615d05e20df03b07d6c2230bcdb2baf0a8b46d2eea6d89d6aebec", "result": "accepted"} |
| 1.4s | `mined` | {"tx": "0x675dbf6f5dd615d05e20df03b07d6c2230bcdb2baf0a8b46d2eea6d89d6aebec", "block": 123, "status": 1} |
| 1.8s | `reorged` | {"block": 123} |
| 5.8s | `dropped` | {"tx": "0x675dbf6f5dd615d05e20df03b07d6c2230bcdb2baf0a8b46d2eea6d89d6aebec"} |
| 5.8s | `sent` | {"tx": "0x675dbf6f5dd615d05e20df03b07d6c2230bcdb2baf0a8b46d2eea6d89d6aebec", "result": "accepted"} |
| 7.4s | `mined` | {"tx": "0x675dbf6f5dd615d05e20df03b07d6c2230bcdb2baf0a8b46d2eea6d89d6aebec", "block": 126, "status": 1} |
| 21.4s | `confirmed` | {"tx": "0x675dbf6f5dd615d05e20df03b07d6c2230bcdb2baf0a8b46d2eea6d89d6aebec", "kind": "original", "block": 126} |
