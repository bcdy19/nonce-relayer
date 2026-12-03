import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useState } from 'react';
import { api } from '../api';
import { ago, short, statusLabel } from '../format';

const filters = ['', 'queued', 'pending', 'confirmed', 'failed', 'cancelled', 'reverted'];

export function Requests({ status, readOnly, onStatus, onOpenSlot }: {
  status: string;
  readOnly: boolean;
  onStatus: (s: string) => void;
  onOpenSlot: (signer: string, nonce: number) => void;
}) {
  const q = useQuery({ queryKey: ['requests', status], queryFn: () => api.requests(status), refetchInterval: 2000 });
  const qc = useQueryClient();
  const cancel = useMutation({ mutationFn: (id: number) => api.cancel(id), onSuccess: () => qc.invalidateQueries() });

  return (
    <div className="requests">
      {!readOnly && <SendForm />}
      <section className="panel">
        <div className="panel-head">
          <h2>요청</h2>
          <div className="filters">
            {filters.map((f) => (
              <button key={f} className={f === status ? 'chip active' : 'chip'} onClick={() => onStatus(f)}>
                {f ? statusLabel[f] : '전체'}
              </button>
            ))}
          </div>
        </div>
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th className="num">#</th>
                <th>멱등키</th>
                <th>상태</th>
                <th>지갑 / 논스</th>
                <th className="num">시도</th>
                <th>받는 주소</th>
                <th>접수</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {(q.data ?? []).map((r) => (
                <tr key={r.id}>
                  <td className="num mono">{r.id}</td>
                  <td className="mono small">{r.idempotencyKey}</td>
                  <td>
                    <span className={`badge status-${r.status}`}>{statusLabel[r.status] ?? r.status}</span>
                    {r.error && <div className="small error-text" title={r.error}>{r.error.slice(0, 48)}</div>}
                  </td>
                  <td>
                    {r.signer && r.nonce != null ? (
                      <button className="link" onClick={() => onOpenSlot(r.signer!, r.nonce!)}>
                        {r.signerLabel} / {r.nonce}
                      </button>
                    ) : (
                      <span className="muted">-</span>
                    )}
                  </td>
                  <td className="num">{r.attempts}</td>
                  <td className="mono small">{short(r.to, 4)}</td>
                  <td className="small muted">{ago(r.createdAt)}</td>
                  <td>
                    {!readOnly && ['queued', 'pending'].includes(r.status) && (
                      <button className="btn btn-small" disabled={cancel.isPending} onClick={() => cancel.mutate(r.id)}>
                        취소
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {q.data?.length === 0 && <p className="empty">요청이 없습니다.</p>}
        </div>
      </section>
    </div>
  );
}

function SendForm() {
  const [to, setTo] = useState('0x000000000000000000000000000000000000bEEF');
  const [value, setValue] = useState('1');
  const [count, setCount] = useState(10);
  const [message, setMessage] = useState('');
  const qc = useQueryClient();
  const send = useMutation({
    mutationFn: async () => {
      const run = Date.now().toString(36);
      let ok = 0;
      for (let i = 0; i < count; i++) {
        await api.createRequest({ idempotencyKey: `console-${run}-${i}`, to, value });
        ok++;
      }
      return ok;
    },
    onSuccess: (n) => {
      setMessage(`${n}건 접수했습니다.`);
      qc.invalidateQueries();
    },
    onError: (e) => setMessage((e as Error).message),
  });
  return (
    <section className="panel">
      <div className="panel-head">
        <h2>요청 보내기</h2>
      </div>
      <form className="send" onSubmit={(e) => { e.preventDefault(); send.mutate(); }}>
        <label>받는 주소<input className="mono" value={to} onChange={(e) => setTo(e.target.value)} /></label>
        <label>금액 (wei)<input className="mono" value={value} onChange={(e) => setValue(e.target.value)} /></label>
        <label>건수<input type="number" min={1} max={500} value={count} onChange={(e) => setCount(Number(e.target.value))} /></label>
        <button className="btn" disabled={send.isPending}>{send.isPending ? '보내는 중…' : '보내기'}</button>
        {message && <p className="message">{message}</p>}
      </form>
    </section>
  );
}
