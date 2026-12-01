import tailwindcss from '@tailwindcss/vite';
import react from '@vitejs/plugin-react-swc';
import path from 'node:path';
import { defineConfig } from 'vite';

const backendTarget = process.env.DEV_BACKEND_URL || 'http://localhost:8081';
export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: {
    proxy: {
      '^/api(?:/|\\?|$)': backendTarget,
      '^/internal/health(?:\\?|$)': backendTarget,
    },
  },
  resolve: {
    alias: {
      '@': path.resolve('./src'),
    },
  },
});
