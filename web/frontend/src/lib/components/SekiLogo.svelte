<script lang="ts">
  interface Props {
    class?: string;
  }

  let { class: className = 'h-7 w-7' }: Props = $props();
</script>

<svg
  xmlns="http://www.w3.org/2000/svg"
  viewBox="0 0 64 64"
  class={className}
  role="img"
  aria-label="seki shield logo with Japanese kanji 関"
>
  <defs>
    <linearGradient id="seki-shield-bg" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#0f172a" />
      <stop offset="100%" stop-color="#1e293b" />
    </linearGradient>
    <linearGradient id="seki-shield-border" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0%" stop-color="#7dd3fc" />
      <stop offset="55%" stop-color="#38bdf8" />
      <stop offset="100%" stop-color="#0284c7" />
    </linearGradient>
  </defs>
  <path
    d="M 32 3.5 L 55 11.2 L 55 29.8 C 55 44.8 45.2 55.2 32 60.5 C 18.8 55.2 9 44.8 9 29.8 L 9 11.2 Z"
    fill="url(#seki-shield-bg)"
    stroke="url(#seki-shield-border)"
    stroke-width="2.8"
    stroke-linejoin="round"
  />
  <path
    d="M 32 7.2 L 51.6 13.8 L 51.6 29.6 C 51.6 42.6 43.2 51.6 32 56.5 C 20.8 51.6 12.4 42.6 12.4 29.6 L 12.4 13.8 Z"
    fill="none"
    stroke="#38bdf8"
    stroke-opacity="0.25"
    stroke-width="1"
    stroke-linejoin="round"
  />
  <path d="M 19.5 15.2 L 19.5 43.2" fill="none" stroke="#e0f2fe" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" />
  <path d="M 19.5 15.2 L 29.4 15.2 L 29.4 24.8 L 19.5 24.8" fill="none" stroke="#e0f2fe" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round" />
  <path d="M 19.5 20.0 L 29.4 20.0" fill="none" stroke="#e0f2fe" stroke-width="2.1" stroke-linecap="round" />
  <path d="M 44.5 15.2 L 44.5 41.6 Q 44.5 43.2 42.6 43.2 L 40.6 43.2" fill="none" stroke="#e0f2fe" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" />
  <path d="M 44.5 15.2 L 34.6 15.2 L 34.6 24.8 L 44.5 24.8" fill="none" stroke="#e0f2fe" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round" />
  <path d="M 34.6 20.0 L 44.5 20.0" fill="none" stroke="#e0f2fe" stroke-width="2.1" stroke-linecap="round" />
  <path d="M 27.4 27.4 L 29.5 30.2" fill="none" stroke="#38bdf8" stroke-width="2.3" stroke-linecap="round" />
  <path d="M 36.6 27.4 L 34.5 30.2" fill="none" stroke="#38bdf8" stroke-width="2.3" stroke-linecap="round" />
  <path d="M 25.4 31.8 L 38.6 31.8" fill="none" stroke="#38bdf8" stroke-width="2.3" stroke-linecap="round" />
  <path d="M 24.0 36.2 L 40.0 36.2" fill="none" stroke="#38bdf8" stroke-width="2.3" stroke-linecap="round" />
  <path d="M 32 31.8 L 32 36.2 Q 31.4 40.4 24.6 43.0" fill="none" stroke="#38bdf8" stroke-width="2.4" stroke-linecap="round" />
  <path d="M 32 36.2 Q 32.6 40.4 39.4 43.0" fill="none" stroke="#38bdf8" stroke-width="2.4" stroke-linecap="round" />
</svg>
