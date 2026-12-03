import type { Signer } from '../api';
import { eth, short } from '../format';

export function SignerList({ signers, selected, onSelect }: { signers: Signer[]; selected?: string; onSelect: (address: string) => void }) {
  return (
    <aside className="panel signers" aria-label="지갑">
      <div className="panel-head">
        <h2>지갑</h2>
        <span className="muted small">{signers.length}개</span>
      </div>
      <ul>
        {signers.map((s) => {
          const inFlight = s.chainNonce == null ? null : s.nextNonce - s.chainNonce;
          const ahead = s.chainNonce != null && s.chainNonce > s.nextNonce;
          return (
            <li key={s.address}>
              <button className={s.address === selected ? 'signer active' : 'signer'} onClick={() => onSelect(s.address)}>
                <div className="signer-top">
                  <b>{s.label}</b>
                  <span className="mono muted">{short(s.address, 4)}</span>
                </div>
                <div className="signer-nonces">
                  <span title="릴레이어가 다음에 내줄 논스">다음 <b>{s.nextNonce}</b></span>
                  <span title="체인의 계정 논스 (이 아래는 모두 블록에 들어감)">체인 <b className={ahead ? 'warn' : ''}>{s.chainNonce ?? '-'}</b></span>
                  <span title="보냈지만 아직 블록에 없는 수">대기 <b>{inFlight == null || inFlight < 0 ? '-' : inFlight}</b></span>
                </div>
                <div className="signer-foot">
                  <span className={s.leaseOwner ? 'lease' : 'lease none'}>
                    {s.leaseOwner ? `${s.leaseOwner} · 세대 ${s.leaseEpoch}` : '임대 없음'}
                  </span>
                  <span className="muted">{eth(s.balance)} ETH</span>
                </div>
              </button>
            </li>
          );
        })}
      </ul>
    </aside>
  );
}
