// Types for vite-precompress.mjs (vite.config.ts imports it). Keep in step with it.
import type { Plugin } from 'vite';

export declare const PRECOMPRESSED_EXTENSIONS: string[];
export declare function precompressible(root: string): string[];
export declare function precompressDirectory(root: string): string[];
export declare function precompressPlugin(): Plugin;
