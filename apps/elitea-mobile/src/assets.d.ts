/** A file Metro bundles as an asset (`assetExts`, metro.config.js): `require` gives its id. */
declare module '*.txt' {
  const asset: number;
  export default asset;
}
