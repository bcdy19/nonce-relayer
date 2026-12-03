import { useQuery } from '@tanstack/react-query';
import { useEffect, useState } from 'react';
import { api } from './api';
import { Header } from './components/Header';
import { NonceStrip } from './components/NonceStrip';
import { Requests } from './components/Requests';
import { SignerList } from './components/SignerList';
import { SlotDetail } from './components/SlotDetail';
import { Stats } from './components/Stats';

type Tab = 'timeline' | 'requests';

// The view lives in the URL hash so a reload (or a link in the README) opens the same thing:
// #timeline/<signer address>/<nonce>, #requests/<status>
function readHash(): { tab: Tab; signer?: string; nonce?: number; status: string } {
  const [tab, a, b] = window.location.hash.replace(/^#/, '').split('/');
  if (tab === 'requests') return { tab, status: a ?? '' };
  return { tab: 'timeline', signer: a || undefined, nonce: b ? Number(b) : undefined, status: '' };
}

export function App() {
  const [view, setView] = useState(readHash);
  useEffect(() => {
    const onHash = () => setView(readHash());
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);
  const go = (hash: string) => {
    window.location.hash = hash;
  };

  const overview = useQuery({ queryKey: ['overview'], queryFn: api.overview });
  const signers = useQuery({ queryKey: ['signers'], queryFn: api.signers });
  const selected = signers.data?.find((s) => s.address.toLowerCase() === view.signer?.toLowerCase()) ?? signers.data?.[0];

  return (
    <div className="page">
      <Header overview={overview.data} error={overview.error} />
      <main className="content">
        <Stats overview={overview.data} />
        <nav className="tabs" aria-label="화면">
          <button className={view.tab === 'timeline' ? 'tab active' : 'tab'} onClick={() => go(`timeline/${selected?.address ?? ''}`)}>
            논스 타임라인
          </button>
          <button className={view.tab === 'requests' ? 'tab active' : 'tab'} onClick={() => go('requests/')}>
            요청
          </button>
        </nav>

        {view.tab === 'timeline' && (
          <div className="timeline-layout">
            <SignerList signers={signers.data ?? []} selected={selected?.address} onSelect={(a) => go(`timeline/${a}`)} />
            <div className="timeline-main">
              {selected ? (
                <NonceStrip signer={selected} selectedNonce={view.nonce} onSelect={(n) => go(`timeline/${selected.address}/${n}`)} />
              ) : (
                <section className="panel"><p className="empty">등록된 지갑이 없습니다.</p></section>
              )}
              {selected && view.nonce !== undefined && (!view.signer || view.signer.toLowerCase() === selected.address.toLowerCase()) && (
                <SlotDetail signer={selected} nonce={view.nonce} readOnly={overview.data?.readOnly ?? true} />
              )}
            </div>
          </div>
        )}

        {view.tab === 'requests' && (
          <Requests
            status={view.status}
            readOnly={overview.data?.readOnly ?? true}
            onStatus={(s) => go(`requests/${s}`)}
            onOpenSlot={(signer, nonce) => go(`timeline/${signer}/${nonce}`)}
          />
        )}
      </main>
    </div>
  );
}
