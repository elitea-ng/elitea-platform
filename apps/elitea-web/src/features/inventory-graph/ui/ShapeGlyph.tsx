/**
 * A small drawing of a node shape, for the legend and the Nodes list: the
 * same shape the canvas draws for the type, so "diamond = service" can be
 * read off the legend and matched on the canvas.
 */
import Box from '@mui/material/Box';

import type { NodeShape } from '../lib/graphEncoding';

const PATHS: Readonly<Record<NodeShape, string>> = {
  ellipse: 'M8 2a6 6 0 1 0 0.001 0z',
  'round-rectangle': 'M4 3h8a2 2 0 0 1 2 2v6a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z',
  diamond: 'M8 1l7 7-7 7-7-7z',
  barrel: 'M3 4q5-3 10 0v8q-5 3-10 0z',
  hexagon: 'M4.5 2h7L15 8l-3.5 6h-7L1 8z',
  tag: 'M2 3h8l4 5-4 5H2z',
  octagon: 'M5 1h6l4 4v6l-4 4H5l-4-4V5z',
};

export interface ShapeGlyphProps {
  readonly shape: NodeShape;
  readonly color: string;
  /** Drawn hollow, in a dashed outline of this colour: the canvas's "other" layer. */
  readonly outline?: string | null;
}

export function ShapeGlyph({ shape, color, outline = null }: ShapeGlyphProps): React.JSX.Element {
  return (
    <Box component="svg" viewBox="0 0 16 16" aria-hidden="true" sx={{ width: (theme) => theme.spacing(2), height: (theme) => theme.spacing(2), flexShrink: 0 }}>
      {outline === null ? (
        <path d={PATHS[shape]} fill={color} />
      ) : (
        <path d={PATHS[shape]} fill={color} stroke={outline} strokeWidth={1.5} strokeDasharray="2 1.5" />
      )}
    </Box>
  );
}
