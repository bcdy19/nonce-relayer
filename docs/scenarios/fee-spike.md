# fee-spike: 대기 중에 base fee가 100배로 뛴다

mempool에 20건이 들어간 뒤 다음 블록의 base fee를 100 gwei로 올린다. 이미 서명한 트랜잭션은 maxFeePerGas가 base fee보다 낮아 채굴되지 않는다. 릴레이어가 같은 논스로 수수료를 올려 교체해야 한다.

- 결과: **통과**
- 실행: `make scenario-fee-spike` (2026-12-03 11:01, 로컬 Anvil, 지갑 2개, 요청 30건)
- 모두 끝날 때까지: 16.5초

## 진행

| 시각 | 한 일 |
| --- | --- |
| 5.8s | 평소 수수료(base fee 0.393 gwei)로 10건 전송, 모두 확정 |
| 6.2s | 블록 생성을 멈추고 20건 전송. 서명한 maxFeePerGas는 최대 1.79 gwei |
| 6.2s | 다음 블록 base fee를 100 gwei로 올리고 블록 생성 재개 |
| 16.5s | 모든 요청 정산 |

## 확인한 것

- ✅ 대기 중이던 20건 중 20건이 수수료를 올린 교체본으로 채굴됨 (교체본 maxFeePerGas 최대 176 gwei)
- ✅ 불변식: 지갑마다 논스 빈칸·중복 없음, 체인의 논스 = 릴레이어의 다음 논스

## 숫자

| 항목 | 값 |
| --- | --- |
| 요청 상태 | confirmed 30 |
| 서명한 트랜잭션 | original 30, replacement 20 |
| 타임라인 이벤트 | assigned 30, confirmed 30, dropped 2, mined 30, sent 70, signed 50 |

## 가장 긴 타임라인: signer-1 / nonce 5

| 시각 | 이벤트 | 내용 |
| --- | --- | --- |
| 5.9s | `assigned` | {"epoch": 1, "request": 12} |
| 5.9s | `signed` | {"tx": "0x117b14429166b1f5e61d8235f4c3676d8ad991d5eba3c1d5f6e894dd333e6107", "tip": "1000000000", "kind": "original", "maxFee": "1786962594"} |
| 5.9s | `sent` | {"tx": "0x117b14429166b1f5e61d8235f4c3676d8ad991d5eba3c1d5f6e894dd333e6107", "result": "accepted"} |
| 10.1s | `dropped` | {"tx": "0x117b14429166b1f5e61d8235f4c3676d8ad991d5eba3c1d5f6e894dd333e6107"} |
| 10.1s | `sent` | {"tx": "0x117b14429166b1f5e61d8235f4c3676d8ad991d5eba3c1d5f6e894dd333e6107", "error": "max fee per gas less than block base fee", "result": "fee_too_low"} |
| 10.3s | `signed` | {"tx": "0xaaaeabd6c549452c0a28f124253549a3180bee7420c86181cfc9725684ab1fee", "tip": "1100000000", "kind": "replacement", "maxFee": "176100000000"} |
| 10.3s | `sent` | {"tx": "0xaaaeabd6c549452c0a28f124253549a3180bee7420c86181cfc9725684ab1fee", "result": "accepted"} |
| 12.3s | `mined` | {"tx": "0xaaaeabd6c549452c0a28f124253549a3180bee7420c86181cfc9725684ab1fee", "block": 12, "status": 1} |
| 16.3s | `confirmed` | {"tx": "0xaaaeabd6c549452c0a28f124253549a3180bee7420c86181cfc9725684ab1fee", "kind": "replacement", "block": 12} |
