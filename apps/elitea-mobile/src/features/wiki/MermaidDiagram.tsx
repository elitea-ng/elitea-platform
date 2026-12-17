import { Asset } from 'expo-asset';
import { File } from 'expo-file-system';
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { StyleSheet, View } from 'react-native';
import { WebView, type WebViewMessageEvent } from 'react-native-webview';

import { useDesign } from '@/design/DesignProvider';

import MERMAID_ASSET from '../../../assets/generated/mermaid.min.txt';

/**
 * A Mermaid diagram of a wiki page, drawn in a sandboxed WebView (#3994 L9).
 *
 * The page is a fixed HTML document with Mermaid inlined: the same version the
 * web app draws with, shipped in the app as an asset (scripts/mermaid-asset.mjs),
 * so drawing needs no network and nothing is fetched from another host. It
 * draws the source with `securityLevel: 'strict'` (no script, no click handlers,
 * labels escaped). A content security policy allows no source at all (inline
 * script and style only), and the WebView refuses every navigation away from
 * the document. The diagram's source travels inside the document as JSON,
 * never as markup. The document reports its height, or that it failed; a
 * failure, a script that cannot be read, or no answer within `DRAW_TIMEOUT_MS`
 * shows `fallback` instead: the source card with "View in the web app".
 */

/** How long a diagram may take to draw before the source is shown instead. */
export const DRAW_TIMEOUT_MS = 15_000;
const MIN_HEIGHT = 80;
const MAX_HEIGHT = 2000;

let script: Promise<string> | null = null;

/** The bundled Mermaid script, read once per app run. Exported for its test. */
export function mermaidScript(): Promise<string> {
  script ??= (async () => {
    const [asset] = await Asset.loadAsync(MERMAID_ASSET);
    if (!asset?.localUri) throw new Error('the diagram script is not in this build');
    return new File(asset.localUri).text();
  })().catch((error: unknown) => {
    script = null;
    throw error;
  });
  return script;
}

/** Script text that cannot close the `<script>` element it is inlined in. */
export function inlineScript(text: string): string {
  return text.replace(/<\/(script)/gi, '<\\/$1');
}

/** `value` as a JavaScript literal that cannot close the script element it sits in. */
function scriptLiteral(value: unknown): string {
  // `<` cannot end the script; U+2028 and U+2029 cannot end a string literal in an older engine.
  return JSON.stringify(value).replace(/</g, '\\u003c').replace(/[\u2028\u2029]/g, (char) => `\\u${char.charCodeAt(0).toString(16)}`);
}

/** The diagram's document, with the Mermaid script inlined. Exported for its test. */
export function mermaidDocument(source: string, dark: boolean, background: string, mermaid: string): string {
  const csp = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:";
  return `<!DOCTYPE html><html><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="${csp}">
<meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=1">
<style>html,body{margin:0;padding:0;background:${background};}#d{display:flex;justify-content:center;}#d svg{max-width:100%;height:auto;}</style>
</head><body><div id="d"></div>
<script>
function post(m){window.ReactNativeWebView&&window.ReactNativeWebView.postMessage(JSON.stringify(m));}
function failed(){post({kind:'error'});}
window.onerror=function(){failed();};
</script>
<script>${inlineScript(mermaid)}</script>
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
  const [library, setLibrary] = useState<string | null>(null);
  const [unreadable, setUnreadable] = useState(false);
  useEffect(() => {
    let live = true;
    mermaidScript().then(
      (text) => live && setLibrary(text),
      () => live && setUnreadable(true),
    );
    return () => {
      live = false;
    };
  }, []);
  const html = useMemo(
    () => (library === null ? '' : mermaidDocument(source, scheme === 'dark', colors.background, library)),
    [library, source, scheme, colors.background],
  );
  // The outcome belongs to the document it came from: a new document starts drawing again.
  const [outcome, setOutcome] = useState<{ html: string; state: DrawState } | null>(null);
  const state: DrawState = outcome?.html === html ? outcome.state : { kind: 'drawing' };
  const settle = (next: DrawState) => setOutcome({ html, state: next });
  useEffect(() => {
    const timer = setTimeout(() => setOutcome((current) => (current?.html === html ? current : { html, state: { kind: 'failed' } })), DRAW_TIMEOUT_MS);
    return () => clearTimeout(timer);
  }, [html]);
  if (unreadable || state.kind === 'failed') return <>{fallback}</>;
  return (
    <View
      style={[styles.frame, { height: state.kind === 'drawn' ? state.height : MIN_HEIGHT, borderColor: colors.separator }]}
      accessible
      accessibilityRole="image"
      accessibilityLabel="Diagram"
      testID="wiki-diagram-drawn">
      {html === '' ? null : <WebView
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
      />}
    </View>
  );
}

const styles = StyleSheet.create({
  frame: { alignSelf: 'stretch', overflow: 'hidden', borderWidth: StyleSheet.hairlineWidth, borderRadius: 8 },
  web: { flex: 1, backgroundColor: 'transparent' },
});
