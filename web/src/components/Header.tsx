import type { Overview } from '../api';
import { fee } from '../format';

export function Header({ overview, error }: { overview?: Overview; error: Error | null }) {
  const head = overview?.head;
  return (
    <header className="header">
      <div className="brand">
        <span className="brand-mark" aria-hidden>
          <i /><i /><i /><i />
        </span>
        <div>nonce-relayer</div>
      </div>
      <div className="chain">
        {error && <span className="sync sync-down">API 연결 끊김</span>}
        {overview && (
          <>
            <span className="chain-item">체인 <b>{overview.chainId}</b></span>
            <span className="chain-item">블록 <b className="mono">{head?.number ?? '-'}</b></span>
            <span className="chain-item">base fee <b>{fee(head?.baseFee)}</b></span>
            {overview.readOnly && <span className="pill pill-warn" title="-workers=false">읽기 전용</span>}
          </>
        )}
      </div>
      <div className="instances" aria-label="relayer 인스턴스">
        {overview?.instances.map((i) => (
          <span key={i.id} className={i.alive ? 'instance alive' : 'instance dead'} title={i.alive ? '살아 있음' : '생존 신호 끊김'}>
            <b>{i.id}</b>
            <small>{i.signers.length ? i.signers.join(' · ') : '지갑 없음'}</small>
          </span>
        ))}
      </div>
    </header>
  );
}
