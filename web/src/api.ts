// Types and calls for the relayer API (see internal/api).

export type Counts = Record<string, number>;

export interface Instance {
  id: string;
  seenAt: string;
  alive: boolean;
  signers: string[];
}

export interface Overview {
  chainId: number;
  readOnly: boolean;
  head: { number?: number; time?: number; baseFee?: string; error?: string };
  requests: Counts;
  attempts: Counts;
  events: Counts;
  instances: Instance[];
}

export interface Signer {
  address: string;
  label: string;
  nextNonce: number;
  chainNonce: number | null;
  balance: string | null;
  leaseOwner: string | null;
  leaseEpoch: number;
  leaseUntil: string | null;
  open: number;
  confirmed: number;
}

export interface Attempt {
  txHash: string;
  kind: 'original' | 'replacement' | 'fill';
  maxFeePerGas: string;
  maxPriorityFeePerGas: string;
  broadcasts: number;
  lastSentAt: string | null;
  lastResult?: string;
  lastError?: string;
  createdAt: string;
}

export interface Slot {
  nonce: number;
  state: 'assigned' | 'broadcast' | 'mined' | 'confirmed' | 'external';
  epoch: number;
  request: { id: number; status: string; cancelRequested: boolean } | null;
  minedTx: string | null;
  minedBlock: number | null;
  minedStatus: number | null;
  minedKind?: string;
  attempts: Attempt[];
}

export interface SlotEvent {
  nonce: number;
  event: string;
  detail: Record<string, unknown>;
  instance: string;
  at: string;
}

export interface RequestRow {
  id: number;
  idempotencyKey: string;
  status: string;
  to: string;
  value: string;
  signer: string | null;
  signerLabel: string;
  nonce: number | null;
  attempts: number;
  error: string | null;
  createdAt: string;
  updatedAt: string;
}

async function call<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, { headers: { 'Content-Type': 'application/json' }, ...init });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error ?? `${res.status} ${res.statusText}`);
  return body as T;
}

export const api = {
  overview: () => call<Overview>('/v1/overview'),
  signers: () => call<{ signers: Signer[] }>('/v1/signers').then((r) => r.signers),
  slots: (address: string, limit = 120) =>
    call<{ slots: Slot[] }>(`/v1/signers/${address}/slots?limit=${limit}`).then((r) => r.slots),
  slot: (address: string, nonce: number) =>
    call<{ slot: Slot; events: SlotEvent[] }>(`/v1/signers/${address}/slots/${nonce}`),
  requests: (status: string) =>
    call<{ requests: RequestRow[] }>(`/v1/requests?limit=100${status ? `&status=${status}` : ''}`).then((r) => r.requests),
  createRequest: (body: { idempotencyKey: string; to: string; value: string }) =>
    call<{ id: number }>('/v1/requests', { method: 'POST', body: JSON.stringify(body) }),
  cancel: (id: number) => call<{ status: string }>(`/v1/requests/${id}/cancel`, { method: 'POST' }),
};
