import { defineUilintConfig } from '@uilint/cli';

export default defineUilintConfig({
  layout: {
    distDir: '../adminpanel/dist',
    server: { host: '127.0.0.1', port: 4377 },
    viewports: { phone: { width: 360, height: 720 }, desktop: { width: 1440, height: 960 } },
    scenarios: { billing: { module: './billing.layout.ts', viewports: ['phone', 'desktop'] } }
  }
});
