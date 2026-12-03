import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type Signer } from '../api';
import { describe, eventLabel, fee, kindLabel, short, stateLabel, statusLabel } from '../format';

export function SlotDetail({ signer, nonce, readOnly }: { signer: Signer; nonce: number; readOnly: boolean }) {
  const q = useQuery({ queryKey: ['slot', signer.address, nonce], queryFn: () => api.slot(signer.address, nonce) });
  const qc = useQueryClient();
  const cancel = useMutation({
    mutationFn: (id: number) => api.cancel(id),
    onSuccess: () => qc.invalidateQueries(),
  });

  if (q.error) return <section className="panel"><p className="message error">{(q.error as Error).message}</p></section>;
  if (!q.data) return <section className="panel"><p className="empty">불러오는 중…</p></section>;
  const { slot, events } = q.data;
  const t0 = events.length ? new Date(events[0].at).getTime() : 0;
  const cancellable = !readOnly && slot.request && ['queued', 'pending'].includes(slot.request.status) && !slot.request.cancelRequested;

  return (
    <section className="panel detail">
      <div className="panel-head">
        <h2>
          {signer.label} · 논스 {slot.nonce} <span className={`badge state-${slot.state}`}>{stateLabel[slot.state]}</span>
        </h2>
        <span className="muted small">
          {slot.request ? (
            <>
              요청 #{slot.request.id} <span className={`badge status-${slot.request.status}`}>{statusLabel[slot.request.status] ?? slot.request.status}</span>
              {slot.request.cancelRequested && ' · 취소 요청됨'}
            </>
          ) : (
            '요청 없음'
          )}
          {cancellable && (
            <button className="btn btn-small" disabled={cancel.isPending} onClick={() => cancel.mutate(slot.request!.id)}>
              취소 (0 ETH로 교체)
            </button>
          )}
        </span>
      </div>

      <h3>서명한 트랜잭션</h3>
      {slot.attempts.length === 0 ? (
        <p className="empty">{slot.state === 'external' ? '릴레이어 밖에서 서명된 트랜잭션이 이 논스를 썼습니다.' : '아직 서명하지 않았습니다.'}</p>
      ) : (
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th>종류</th>
                <th>해시</th>
                <th className="num">tip</th>
                <th className="num">maxFee</th>
                <th className="num">전송</th>
                <th>마지막 응답</th>
              </tr>
            </thead>
            <tbody>
              {slot.attempts.map((a) => (
                <tr key={a.txHash} className={a.txHash === slot.minedTx ? 'row-mined' : ''}>
                  <td>
                    <span className={`badge kind-${a.kind}`}>{kindLabel[a.kind]}</span>
                    {a.txHash === slot.minedTx && <span className="mined-mark" title="블록에 들어간 트랜잭션">채굴됨</span>}
                  </td>
                  <td className="mono" title={a.txHash}>{short(a.txHash, 8)}</td>
                  <td className="num">{fee(a.maxPriorityFeePerGas)}</td>
                  <td className="num">{fee(a.maxFeePerGas)}</td>
                  <td className="num">{a.broadcasts}</td>
                  <td className="small" title={a.lastError}>{a.lastResult ?? '-'}{a.lastError ? ` · ${a.lastError.slice(0, 60)}` : ''}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <h3>일어난 일</h3>
      <ol className="events">
        {events.map((e, i) => (
          <li key={i} className={`event event-${e.event}`}>
            <span className="event-time mono">+{((new Date(e.at).getTime() - t0) / 1000).toFixed(1)}s</span>
            <span className="event-name">{eventLabel[e.event] ?? e.event}</span>
            <span className="event-text">{describe(e)}</span>
            <span className="event-instance muted">{e.instance}</span>
          </li>
        ))}
      </ol>
    </section>
  );
}
