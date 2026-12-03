import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

// `npm run dev` proxies the API to a relayer (make relayer).
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5175,
    proxy: { '/v1': 'http://127.0.0.1:8100', '/healthz': 'http://127.0.0.1:8100' },
  },
});
