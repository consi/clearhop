import { defineConfig } from 'vite';
import solid from 'vite-plugin-solid';

export default defineConfig({
  plugins: [solid()],
  assetsInclude: ['**/models.bin'],
  worker: { format: 'es' },
  build: { outDir: '../dist', emptyOutDir: true, target: 'es2023', assetsInlineLimit: 0, modulePreload: { polyfill: false } },
  // "clearhop web" must run on its usual port during the development
  server: { proxy: { '/ws': { target: 'ws://127.0.0.1:8080', ws: true, changeOrigin: true, rewriteWsOrigin: true }, '/places.json': 'http://127.0.0.1:8080', '/files': 'http://127.0.0.1:8080' }, fs: { allow: ['../..'] } },
});
