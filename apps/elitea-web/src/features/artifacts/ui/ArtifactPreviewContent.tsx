import type { ReactNode } from 'react';
import { useMemo } from 'react';

import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { CodeMirrorEditor } from '@/shared/ui/CodeMirrorEditor';
import { DefaultMarkdown } from '@/shared/ui/DefaultMarkdown';
import { IsolatedHtmlPreview } from '@/shared/ui/IsolatedHtmlPreview';
import { MermaidDiagram } from '@/shared/ui/MermaidDiagram';

import { parseDataFile, type ArtifactPreviewKind } from '../lib/artifactParsers';
import { DocxPreview } from './DocxPreview';
import { MdxPreview } from './MdxPreview';
import { PdfPreview } from './PdfPreview';
import { PreviewUnavailable } from './PreviewUnavailable';

interface ArtifactPreviewContentProps {
  readonly kind: ArtifactPreviewKind;
  readonly filename: string;
  readonly content: string;
  readonly imageUrl?: string;
  /** The fetched bytes of a `pdf` kind file. */
  readonly pdfData?: Blob;
  /** The fetched bytes of a `docx` kind file. */
  readonly docxData?: Blob;
  readonly mode: 'code' | 'rendered';
  readonly onChange: (content: string) => void;
  readonly onDownload: () => void;
  /** File exceeds its kind's preview size cap — content was never fetched. */
  readonly isOversized?: boolean;
}

function DataPreview({ content, kind }: { readonly content: string; readonly kind: 'csv' | 'tsv' }): ReactNode {
  const data = useMemo(() => parseDataFile(content, kind), [content, kind]);
  if (data.headers.length === 0) {
    return <Typography>{t('artifacts.preview.noData', 'No data to display.')}</Typography>;
  }
  return (
    <TableContainer
      component={Paper}
      sx={{ maxHeight: '100%' }}
    >
      <Table
        size="small"
        stickyHeader
      >
        <TableHead>
          <TableRow>
            {data.headers.map((header, index) => <TableCell key={`${header}-${index}`}>{header || `Column ${index + 1}`}</TableCell>)}
          </TableRow>
        </TableHead>
        <TableBody>
          {data.rows.map((row, rowIndex) => (
            <TableRow key={rowIndex}>
              {data.headers.map((_header, cellIndex) => <TableCell key={cellIndex}>{row[cellIndex] ?? ''}</TableCell>)}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </TableContainer>
  );
}

/** Why a file is download-only, or `undefined` when the preview shows it. */
function downloadOnlyMessage(props: ArtifactPreviewContentProps): string | undefined {
  if (props.isOversized) {
    return t('artifacts.preview.tooLarge', 'This file is too large to preview. Download it to view the contents.');
  }
  if (props.kind === 'doc') {
    return t(
      'artifacts.preview.docUnavailable',
      'Word 97-2003 documents (.doc) cannot be previewed. Download the file to open it in Word, or save it as .docx.',
    );
  }
  if (props.kind === 'unsupported') return t('artifacts.preview.typeUnavailable', 'This file type cannot be previewed.');
  return undefined;
}

type KindView = ((props: ArtifactPreviewContentProps) => ReactNode) | undefined;

function ImageView(props: ArtifactPreviewContentProps): ReactNode {
  return props.imageUrl === undefined ? (
    <Typography>{t('artifacts.preview.noImage', 'No image to display.')}</Typography>
  ) : (
    <Box
      component="img"
      src={props.imageUrl}
      alt={props.filename}
      sx={{ maxWidth: '100%', maxHeight: '100%', objectFit: 'contain' }}
    />
  );
}

function PdfView(props: ArtifactPreviewContentProps): ReactNode {
  return props.pdfData === undefined ? (
    <Typography>{t('artifacts.preview.noPdf', 'No PDF to display.')}</Typography>
  ) : (
    <PdfPreview
      data={props.pdfData}
      filename={props.filename}
      onDownload={props.onDownload}
    />
  );
}

function DocxView(props: ArtifactPreviewContentProps): ReactNode {
  return props.docxData === undefined ? (
    <Typography>{t('artifacts.preview.noDocx', 'No document to display.')}</Typography>
  ) : (
    <DocxPreview
      data={props.docxData}
      filename={props.filename}
      onDownload={props.onDownload}
    />
  );
}

/**
 * Images, PDFs and Word documents are shown, never edited: no Code mode.
 * Typed over every kind, so a new kind does not compile until it is placed.
 */
const SHOWN_ONLY_VIEWS: Readonly<Record<ArtifactPreviewKind, KindView>> = {
  image: ImageView,
  pdf: PdfView,
  docx: DocxView,
  markdown: undefined,
  mdx: undefined,
  csv: undefined,
  tsv: undefined,
  mermaid: undefined,
  html: undefined,
  text: undefined,
  doc: undefined,
  unsupported: undefined,
};

const DataView = (props: ArtifactPreviewContentProps): ReactNode => (
  <DataPreview
    content={props.content}
    kind={props.kind === 'tsv' ? 'tsv' : 'csv'}
  />
);

/**
 * The Rendered view of each kind that has one next to Code. Typed over every
 * kind, so a new kind does not compile until it is placed.
 */
const RENDERED_VIEWS: Readonly<Record<ArtifactPreviewKind, KindView>> = {
  markdown: (props) => <DefaultMarkdown markdown={props.content} />,
  mdx: (props) => <MdxPreview content={props.content} />,
  csv: DataView,
  tsv: DataView,
  mermaid: (props) => (
    <MermaidDiagram
      code={props.content}
      data-testid="artifacts-mermaid-preview"
    />
  ),
  // The page runs in the null-origin sandbox the chat preview uses: scripts
  // run, but cannot reach this app, its session or the network (issue 3377).
  html: (props) => (
    <IsolatedHtmlPreview
      html={props.content}
      title={props.filename}
      onDownload={props.onDownload}
    />
  ),
  text: undefined,
  image: undefined,
  pdf: undefined,
  docx: undefined,
  doc: undefined,
  unsupported: undefined,
};

export function ArtifactPreviewContent(props: ArtifactPreviewContentProps): ReactNode {
  const unavailable = downloadOnlyMessage(props);
  if (unavailable !== undefined) {
    return (
      <PreviewUnavailable
        message={unavailable}
        onDownload={props.onDownload}
      />
    );
  }
  const shown = SHOWN_ONLY_VIEWS[props.kind];
  if (shown !== undefined) return shown(props);
  const rendered = props.mode === 'rendered' ? RENDERED_VIEWS[props.kind] : undefined;
  if (rendered !== undefined) return rendered(props);
  return (
    <CodeMirrorEditor
      value={props.content}
      onChange={props.onChange}
      height="100%"
      minHeight="24rem"
      aria-label={`Edit ${props.filename}`}
    />
  );
}
