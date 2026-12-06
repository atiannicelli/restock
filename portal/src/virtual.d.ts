declare module 'virtual:maki-icons' {
  /** SVG path data of Maki icons on a 15 × 15 grid, by icon name. */
  const paths: Record<string, string>;
  export default paths;
}

declare module 'maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url' {
  const url: string;
  export default url;
}
