/** Opening the system browser. The address holds the state and the PKCE challenge, never a secret. */
import { spawn } from "node:child_process";

export function openBrowser(url: string, platform: NodeJS.Platform = process.platform): Promise<boolean> {
  const [command, args] =
    platform === "darwin" ? ["open", [url]]
      : platform === "win32" ? ["rundll32", ["url.dll,FileProtocolHandler", url]]
        : ["xdg-open", [url]];
  return new Promise((resolve) => {
    try {
      const child = spawn(command, args, { stdio: "ignore", detached: true });
      child.once("error", () => resolve(false));
      // A failed opener exits at once; one that keeps running has opened a window.
      const timer = setTimeout(() => resolve(true), 1_500);
      child.once("exit", (code) => {
        clearTimeout(timer);
        resolve(code === 0);
      });
      child.unref();
    } catch {
      resolve(false);
    }
  });
}
