import { cloneElement, isValidElement, type ReactNode } from 'react';

/** The props of the library's nodes that hold more nodes (a list's items, a table's cells). */
const NODE_PROPS = ['children', 'li', 'header', 'rows'] as const;

function stable(node: ReactNode, key: string): ReactNode {
  if (Array.isArray(node)) return withStableKeys(node);
  if (!isValidElement<Record<string, unknown>>(node)) return node;
  const props: Record<string, unknown> = { key };
  for (const name of NODE_PROPS) {
    const inner = node.props[name];
    if (Array.isArray(inner)) props[name] = withStableKeys(inner as ReactNode[]);
  }
  return cloneElement(node, props);
}

/**
 * The same nodes, keyed by their place. react-native-marked gives every node a new key on every
 * parse, so each step of a growing answer would throw away the whole answer and draw it again,
 * which flickers. Keyed by place, only the end of the answer changes.
 */
export function withStableKeys(nodes: readonly ReactNode[]): ReactNode[] {
  return nodes.map((node, index) => stable(node, String(index)));
}
