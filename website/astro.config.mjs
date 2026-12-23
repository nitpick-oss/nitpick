import { defineConfig, passthroughImageService } from 'astro/config';
import starlight from '@astrojs/starlight';

export default defineConfig({
  site: 'https://nitpick-oss.github.io',
  base: '/nitpick',
  outDir: '../public',
  trailingSlash: 'always',
  image: {
    service: passthroughImageService(),
  },
  integrations: [
    starlight({
      title: 'nitpick',
      description: 'Self-hosted, model-agnostic pull request review.',
      logo: {
        src: './assets/mark.svg',
        alt: 'nitpick',
      },
      favicon: '/assets/favicon.svg',
      social: [
        {
          icon: 'github',
          label: 'GitHub',
          href: 'https://github.com/nitpick-oss/nitpick',
        },
      ],
      editLink: {
        baseUrl: 'https://github.com/nitpick-oss/nitpick/blob/main/',
      },
      components: {
        PageTitle: './src/components/PageTitle.astro',
      },
      customCss: ['./src/styles/nitpick.css'],
      expressiveCode: {
        themes: ['github-dark-default', 'github-light-default'],
        styleOverrides: {
          borderRadius: '0.625rem',
          codeFontFamily: "'Geist Mono Variable', ui-monospace, SFMono-Regular, Menlo, monospace",
          codeFontSize: '0.84375rem',
          codeLineHeight: '1.6',
          uiFontFamily: "'Geist Variable', ui-sans-serif, system-ui, sans-serif",
          frames: {
            shadowColor: 'transparent',
          },
        },
      },
      head: [
        {
          tag: 'meta',
          attrs: {
            property: 'og:type',
            content: 'website',
          },
        },
        {
          tag: 'meta',
          attrs: {
            property: 'og:image',
            content: 'https://nitpick-oss.github.io/nitpick/assets/social.png',
          },
        },
        {
          tag: 'meta',
          attrs: {
            name: 'twitter:card',
            content: 'summary_large_image',
          },
        },
      ],
      sidebar: [
        {
          label: 'Start here',
          items: [
            { label: 'First review', slug: 'docs/getting-started' },
            { label: 'How a review runs', slug: 'docs/how-a-review-runs' },
            { label: 'GitHub Actions & CI', slug: 'docs/ci' },
          ],
        },
        {
          label: 'Workflows',
          items: [
            { label: 'Guide overview', slug: 'docs/guide' },
            { label: 'Reviewing changes', slug: 'docs/guide/reviewing-changes' },
            { label: 'Swarm review', slug: 'docs/swarm-review' },
            { label: 'Agents & MCP', slug: 'docs/guide/agents-and-mcp' },
            { label: 'Execution evidence', slug: 'docs/guide/execution-evidence' },
            { label: 'All workflows', slug: 'docs/usage' },
          ],
        },
        {
          label: 'Configuration',
          items: [
            { label: 'Configuration guide', slug: 'docs/configuration' },
            { label: 'Providers & models', slug: 'docs/providers' },
            { label: 'Static analyzers', slug: 'docs/analyzers' },
          ],
        },
        {
          label: 'Self-hosted Server',
          items: [
            { label: 'Server overview', slug: 'docs/server' },
            { label: 'Notary & attestations', slug: 'docs/notary' },
            { label: 'Insights & spend', slug: 'docs/insights' },
            { label: 'Access & SSO', slug: 'docs/access' },
            { label: 'Observability', slug: 'docs/observability' },
          ],
        },
        {
          label: 'Security & Trust',
          items: [
            { label: 'Trust model', slug: 'docs/trust-model' },
            { label: 'Security policy', slug: 'docs/security' },
          ],
        },
        {
          label: 'Reference',
          items: [
            { label: 'CLI reference', slug: 'docs/reference/cli' },
            { label: 'Configuration reference', slug: 'docs/configuration-reference' },
          ],
        },
        {
          label: 'Benchmarks & Project',
          collapsed: true,
          items: [
            { label: 'Empirical findings', slug: 'docs/findings' },
            { label: 'Measurement rules', slug: 'docs/measurement' },
            { label: 'Against Incumbent', slug: 'docs/comparison' },
            { label: 'Knowledge evaluation', slug: 'docs/knowledge-evaluation' },
            { label: 'Development', slug: 'docs/development' },
            { label: 'The name', slug: 'docs/rebrand' },
          ],
        },
      ],
    }),
  ],
});
