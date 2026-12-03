import type { SlotEvent } from './api';

export const short = (hex: string | null | undefined, n = 6) =>
  hex ? `${hex.slice(0, n + 2)}…${hex.slice(-4)}` : '-';

export function gwei(wei: string | undefined | null): string {
  if (!wei) return '-';
  const v = Number(BigInt(wei)) / 1e9;
  if (v >= 100) return v.toFixed(0);
  if (v >= 1) return v.toFixed(2);
  if (v >= 0.001) return v.toFixed(3);
  return '<0.001';
}

/** A fee per gas with its unit: gwei, or wei when it is tiny (an idle local chain). */
export function fee(wei: string | undefined | null): string {
  if (!wei) return '-';
  const n = BigInt(wei);
  return n < 1_000_000n ? `${n.toLocaleString()} wei` : `${gwei(wei)} gwei`;
}

export function eth(wei: string | null): string {
  if (wei == null) return '-';
  const v = Number(BigInt(wei) / 10n ** 12n) / 1e6;
  return v.toLocaleString('ko-KR', { maximumFractionDigits: 4 });
}

export const clock = (iso: string) =>
  new Date(iso).toLocaleTimeString('ko-KR', { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' });

export function ago(iso: string): string {
  const s = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000);
  if (s < 60) return `${s.toFixed(0)}초 전`;
  if (s < 3600) return `${(s / 60).toFixed(0)}분 전`;
  return `${(s / 3600).toFixed(0)}시간 전`;
}

export const stateLabel: Record<string, string> = {
  assigned: '배정',
  broadcast: '전송됨',
  mined: '블록 포함',
  confirmed: '확정',
  external: '외부 사용',
};

export const statusLabel: Record<string, string> = {
  queued: '대기',
  pending: '진행 중',
  confirmed: '확정',
  reverted: 'revert',
  failed: '실패',
  cancelled: '취소',
};

export const kindLabel: Record<string, string> = {
  original: '원본',
  replacement: '교체본',
  fill: '0 ETH 채움',
};

const sendResult: Record<string, string> = {
  accepted: '노드가 받음',
  already_known: '노드에 이미 있음 (성공으로 처리)',
  nonce_too_low: '논스가 이미 쓰임',
  underpriced: '교체 수수료 부족',
  fee_too_low: '가격 미달로 거절',
  rejected: '노드가 거절',
  unknown: '응답 없음',
};

export const eventLabel: Record<string, string> = {
  assigned: '논스 배정',
  signed: '서명',
  sent: '전송',
  mined: '블록 포함',
  confirmed: '확정',
  reorged: '블록이 사라짐',
  dropped: '노드가 잃음',
  external: '외부에서 사용됨',
  request_failed: '요청 실패',
  signer_unfunded: '지갑 잔고 부족',
  bump_capped: '수수료 상한에 막힘',
};

/** One line describing what an event says. */
export function describe(e: SlotEvent): string {
  const d = e.detail as Record<string, string | number | undefined>;
  switch (e.event) {
    case 'assigned':
      return `요청 #${d.request} · 임대 세대 ${d.epoch}`;
    case 'signed':
      return `${kindLabel[String(d.kind)] ?? d.kind} ${short(String(d.tx))} · tip ${fee(String(d.tip))} / maxFee ${fee(String(d.maxFee))}`;
    case 'sent':
      return `${sendResult[String(d.result)] ?? d.result}${d.error ? ` — ${d.error}` : ''}`;
    case 'mined':
      return `블록 ${d.block}${d.status === 0 ? ' (revert)' : ''} · ${short(String(d.tx))}`;
    case 'confirmed':
      return `블록 ${d.block} · ${kindLabel[String(d.kind)] ?? d.kind ?? ''}`;
    case 'reorged':
      return `블록 ${d.block}이 체인에서 사라져 대기로 되돌림`;
    case 'dropped':
      return `${short(String(d.tx))} 저장한 바이트로 다시 전송`;
    case 'request_failed':
      return String(d.error ?? '');
    case 'external':
      return d.request ? `요청 #${d.request}은 대기열로 돌아감` : '릴레이어가 내주지 않은 논스';
    case 'signer_unfunded':
      return `잔고 ${eth(String(d.balance))} ETH, 필요 ${eth(String(d.needed))} ETH`;
    case 'bump_capped':
      return `필요 ${fee(String(d.needed))}, 상한 ${fee(String(d.cap))}`;
    default:
      return JSON.stringify(e.detail);
  }
}
