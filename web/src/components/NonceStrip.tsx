import { useQuery } from '@tanstack/react-query';
import { api, type Signer, type Slot } from '../api';
import { kindLabel, stateLabel, statusLabel } from '../format';

function cellTitle(s: Slot): string {
  const parts = [`논스 ${s.nonce}: ${stateLabel[s.state]}`];
  if (s.request) parts.push(`요청 #${s.request.id} (${statusLabel[s.request.status] ?? s.request.status})`);
  if (s.attempts.length > 1) parts.push(`시도 ${s.attempts.length}건: ${s.attempts.map((a) => kindLabel[a.kind]).join(' → ')}`);
  if (s.minedBlock != null) parts.push(`블록 ${s.minedBlock}`);
  return parts.join('\n');
}

export function NonceStrip({ signer, selectedNonce, onSelect }: { signer: Signer; selectedNonce?: number; onSelect: (nonce: number) => void }) {
  const slots = useQuery({ queryKey: ['slots', signer.address], queryFn: () => api.slots(signer.address) });
  const list = [...(slots.data ?? [])].reverse(); // oldest left
  const chain = signer.chainNonce;

  return (
    <section className="panel">
      <div className="panel-head">
        <h2>{signer.label} 논스 타임라인</h2>
      </div>
      <div className="strip" role="list">
        {list.map((s) => {
          const replacements = s.attempts.filter((a) => a.kind === 'replacement').length;
          const filled = s.attempts.some((a) => a.kind === 'fill');
          const reqStatus = s.request?.status;
          const cls = [
            'cell',
            `cell-${s.state}`,
            filled ? 'cell-fill' : '',
            reqStatus === 'failed' ? 'cell-failed' : '',
            reqStatus === 'cancelled' ? 'cell-cancelled' : '',
            s.nonce === selectedNonce ? 'cell-selected' : '',
            chain != null && s.nonce === chain ? 'cell-head' : '',
          ].join(' ');
          return (
            <button key={s.nonce} role="listitem" className={cls} title={cellTitle(s)} onClick={() => onSelect(s.nonce)}>
              <span className="cell-nonce">{s.nonce}</span>
              {replacements > 0 && <span className="cell-badge">↑{replacements}</span>}
              {filled && <span className="cell-badge fill">0</span>}
            </button>
          );
        })}
        <span className="cell cell-next" title="릴레이어가 다음에 내줄 논스">
          <span className="cell-nonce">{signer.nextNonce}</span>
        </span>
      </div>
      <div className="legend">
        <span><i className="sw cell-assigned" />배정</span>
        <span><i className="sw cell-broadcast" />전송됨</span>
        <span><i className="sw cell-mined" />블록 포함</span>
        <span><i className="sw cell-confirmed" />확정</span>
        <span><i className="sw cell-external" />외부 사용</span>
        <span><b className="legend-badge">↑2</b>수수료 교체 횟수</span>
        <span><b className="legend-badge fill">0</b>0 ETH 채움</span>
        <span><i className="sw sw-failed" />요청 실패</span>
        <span><i className="sw sw-head" />체인 논스 (줄 맨 앞)</span>
      </div>
    </section>
  );
}
