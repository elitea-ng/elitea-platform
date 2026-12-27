/**
 * The address the console is served at: the one place the web app names it
 * (Vite's `base` for the console build, in `vite.config.ts`, is the same
 * value, which a config file cannot import from here). The router, the links
 * from the app, the bell and the pages that link to another console page read
 * it from here.
 */
export const CONSOLE_BASE_PATH = '/console';

/**
 * The word the console's routes take where an API path has a `{mode}` or a
 * `{scope}` (`/console/users/console/...`). The stored mode, in a request body
 * or a column, is still `administration`; only the address changes.
 */
export const CONSOLE_MODE = 'console';
