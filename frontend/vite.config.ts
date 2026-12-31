import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';

export default defineConfig({
  plugins: [react()],
  server: {
    // Loopback only: the dev server has no TLS, and browsers accept the Secure
    // session cookie over plain HTTP only from the local machine.
    host: '127.0.0.1',
    // The API docs page imports api/openapi.yaml, which is outside of this folder.
    fs: { allow: ['.', '../api'] },
    proxy: {
      '/api': 'http://127.0.0.1:8080',
    },
  },
});
