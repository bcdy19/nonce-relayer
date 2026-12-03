import type { Overview } from '../api';
import { eventLabel, kindLabel, statusLabel } from '../format';

const recovery = ['dropped', 'reorged', 'external', 'request_failed', 'signer_unfunded', 'bump_capped'];

export function Stats({ overview }: { overview?: Overview }) {
  if (!overview) return <div className="stats skeleton" />;
  const r = overview.requests;
  const a = overview.attempts;
  return (
    <div className="stats">
      <div className="stat">
        <span>요청</span>
        <div className="stat-row">
          {['queued', 'pending', 'confirmed', 'failed', 'cancelled', 'reverted'].map((s) => (
            <span key={s} className="count">
              <b>{(r[s] ?? 0).toLocaleString()}</b> {statusLabel[s]}
            </span>
          ))}
        </div>
      </div>
      <div className="stat">
        <span>서명한 트랜잭션</span>
        <div className="stat-row">
          {['original', 'replacement', 'fill'].map((k) => (
            <span key={k} className="count">
              <b>{(a[k] ?? 0).toLocaleString()}</b> {kindLabel[k]}
            </span>
          ))}
        </div>
      </div>
      <div className="stat">
        <span>복구한 일</span>
        <div className="stat-row">
          {recovery.map((e) => (
            <span key={e} className={(overview.events[e] ?? 0) > 0 ? 'count hot' : 'count'}>
              <b>{overview.events[e] ?? 0}</b> {eventLabel[e]}
            </span>
          ))}
        </div>
      </div>
    </div>
  );
}
