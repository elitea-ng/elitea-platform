import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { StyleSheet, View } from 'react-native';
import { WebView, type WebViewMessageEvent } from 'react-native-webview';

import { useDesign } from '@/design/DesignProvider';

/**
 * A Mermaid diagram of a wiki page, drawn in a sandboxed WebView (#3994 L9).
 *
 * The page is a fixed HTML document: Mermaid (pinned to the web app's version,
 * loaded with its Subresource Integrity hash, so a changed file never runs)
 * draws the source with `securityLevel: 'strict'` (no script, no click
 * handlers, labels escaped). A content security policy lets the document
 * load that one script and nothing else, and the WebView refuses every
 * navigation away from it. The diagram's source travels inside the document
 * as JSON, never as markup. The document reports its height, or that it
 * failed; a failure, a script that cannot be loaded (offline, a blocked host)
 * or no answer within `DRAW_TIMEOUT_MS` shows `fallback` instead: the source
 * card with "View in the web app".
 */

export const MERMAID_VERSION = '12.4.1';
export const MERMAID_SCRIPT = `https://cdn.jsdelivr.net/npm/mermaid@${MERMAID_VERSION}/dist/mermaid.min.js`;
/** sha384 of mermaid@12.4.1 dist/mermaid.min.js (the npm tarball's file, which the CDN serves byte for byte). */
export const MERMAID_INTEGRITY = 'sha384-z0cuOi4jvuyyFKlaE/uufTDT1IuX+FasUgwIYWcQpTQbzihEruzZs4waB7YMxREO';
/** How long a diagram may take to load and draw before the source is shown instead. */
export const DRAW_TIMEOUT_MS = 15_000;
const MIN_HEIGHT = 80;
const MAX_HEIGHT = 2000;

/** `value` as a JavaScript literal that cannot close the script element it sits in. */
function scriptLiteral(value: unknown): string {
  // `<` cannot end the script; U+2028 and U+2029 cannot end a string literal in an older engine.
  return JSON.stringify(value).replace(/</g, '\\u003c').replace(/[\u2028\u2029]/g, (char) => `\\u${char.charCodeAt(0).toString(16)}`);
}

/** The diagram's document. Exported for its test. */
export function mermaidDocument(source: string, dark: boolean, background: string): string {
  const csp = `default-src 'none'; script-src 'unsafe-inline' ${MERMAID_SCRIPT}; style-src 'unsafe-inline'; img-src data:; font-src data:`;
  return `<!DOCTYPE html><html><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="${csp}">
<meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=1">
<style>html,body{margin:0;padding:0;background:${background};}#d{display:flex;justify-content:center;}#d svg{max-width:100%;height:auto;}</style>
</head><body><div id="d"></div>
<script>
function post(m){window.ReactNativeWebView&&window.ReactNativeWebView.postMessage(JSON.stringify(m));}
function failed(){post({kind:'error'});}
</script>
<script src="${MERMAID_SCRIPT}" integrity="${MERMAID_INTEGRITY}" crossorigin="anonymous" onerror="failed()"></script>
<script>
(function(){
  if(typeof mermaid==='undefined'){failed();return;}
  try{
    mermaid.initialize({startOnLoad:false,securityLevel:'strict',theme:${scriptLiteral(dark ? 'dark' : 'default')}});
    mermaid.render('m',${scriptLiteral(source)}).then(function(r){
      var d=document.getElementById('d');d.innerHTML=r.svg;
      post({kind:'drawn',height:Math.ceil(d.getBoundingClientRect().height)});
    },failed);
  }catch(e){failed();}
})();
</script></body></html>`;
}

type DrawState = { kind: 'drawing' } | { kind: 'drawn'; height: number } | { kind: 'failed' };

/** What a message from the document means for the diagram. Exported for its test. */
export function readDrawMessage(data: string): DrawState | null {
  try {
    const message = JSON.parse(data) as { kind?: unknown; height?: unknown };
    if (message.kind === 'error') return { kind: 'failed' };
    if (message.kind === 'drawn' && typeof message.height === 'number' && Number.isFinite(message.height)) {
      return { kind: 'drawn', height: Math.min(MAX_HEIGHT, Math.max(MIN_HEIGHT, message.height)) };
    }
  } catch {
    // Not one of the document's messages.
  }
  return null;
}

/** Only the document itself loads; any navigation away (a link in a label) is refused. */
export const onlyTheDocument = (request: { url: string }): boolean => request.url === 'about:blank' || request.url.startsWith('data:');

export function MermaidDiagram({ source, fallback }: { source: string; fallback: ReactNode }) {
  const { colors, scheme } = useDesign();
  const html = useMemo(() => mermaidDocument(source, scheme === 'dark', colors.background), [source, scheme, colors.background]);
  // The outcome belongs to the document it came from: a new document starts drawing again.
  const [outcome, setOutcome] = useState<{ html: string; state: DrawState } | null>(null);
  const state: DrawState = outcome?.html === html ? outcome.state : { kind: 'drawing' };
  const settle = (next: DrawState) => setOutcome({ html, state: next });
  useEffect(() => {
    const timer = setTimeout(() => setOutcome((current) => (current?.html === html ? current : { html, state: { kind: 'failed' } })), DRAW_TIMEOUT_MS);
    return () => clearTimeout(timer);
  }, [html]);
  if (state.kind === 'failed') return <>{fallback}</>;
  return (
    <View
      style={[styles.frame, { height: state.kind === 'drawn' ? state.height : MIN_HEIGHT, borderColor: colors.separator }]}
      accessible
      accessibilityRole="image"
      accessibilityLabel="Diagram"
      testID="wiki-diagram-drawn">
      <WebView
        source={{ html, baseUrl: 'about:blank' }}
        originWhitelist={['about:*', 'data:*']}
        onShouldStartLoadWithRequest={onlyTheDocument}
        onMessage={(event: WebViewMessageEvent): void => {
          const next = readDrawMessage(event.nativeEvent.data);
          if (next !== null) settle(next);
        }}
        onError={() => settle({ kind: 'failed' })}
        onHttpError={() => settle({ kind: 'failed' })}
        javaScriptEnabled
        domStorageEnabled={false}
        allowFileAccess={false}
        incognito
        scrollEnabled={false}
        setSupportMultipleWindows={false}
        style={styles.web}
        testID="wiki-diagram-webview"
      />
    </View>
  );
}

const styles = StyleSheet.create({
  frame: { alignSelf: 'stretch', overflow: 'hidden', borderWidth: StyleSheet.hairlineWidth, borderRadius: 8 },
  web: { flex: 1, backgroundColor: 'transparent' },
});
