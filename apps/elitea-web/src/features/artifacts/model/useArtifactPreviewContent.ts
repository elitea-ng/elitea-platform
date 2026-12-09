import { useEffect, useState } from 'react';

import { fetchArtifactBlob } from '@/shared/api/artifacts';
import { getConfig } from '@/shared/config';

import { artifactImageBlob, type ArtifactPreviewKind } from '../lib/artifactParsers';

interface PreviewContentSource {
  readonly projectId: string;
  readonly bucket: string;
  readonly fileKey: string;
  readonly fileName: string;
  readonly fileSize: number | undefined;
  readonly lastModified: string | undefined;
  readonly kind: ArtifactPreviewKind;
  /** False for download-only and oversized files: nothing is fetched. */
  readonly needsContent: boolean;
}

interface PreviewContentState {
  readonly originalContent: string;
  readonly setOriginalContent: (content: string) => void;
  readonly editedContent: string;
  readonly setEditedContent: (content: string) => void;
  readonly imageUrl: string | undefined;
  /** The fetched bytes of a `pdf` or `docx` kind file, which are shown, not edited as text. */
  readonly fileData: Blob | undefined;
  readonly loading: boolean;
  readonly error: string | undefined;
  readonly setError: (error: string | undefined) => void;
}

/** Kinds whose bytes are handed to their viewer as they are, never read as text. */
function keepsBytes(kind: ArtifactPreviewKind): boolean {
  return kind === 'pdf' || kind === 'docx';
}

/**
 * Fetches what the Artifacts preview shows for one file: its text, an image
 * object URL, or the raw bytes of a PDF or DOCX. Moved out of
 * `FilePreviewCanvas` unchanged in behaviour.
 */
export function useArtifactPreviewContent(source: PreviewContentSource): PreviewContentState {
  const { projectId, bucket, fileKey, fileName, fileSize, lastModified, kind, needsContent } = source;
  const [originalContent, setOriginalContent] = useState('');
  const [editedContent, setEditedContent] = useState('');
  const [imageUrl, setImageUrl] = useState<string>();
  const [fileData, setFileData] = useState<Blob>();
  const [loading, setLoading] = useState(needsContent);
  const [error, setError] = useState<string>();

  useEffect(() => {
    setOriginalContent('');
    setEditedContent('');
    setError(undefined);
    setFileData(undefined);
    setLoading(needsContent);
    if (!needsContent) return;
    const controller = new AbortController();
    const config = getConfig();
    if (config.status !== 'ok') {
      setError('Runtime configuration is unavailable.');
      setLoading(false);
      return;
    }
    let active = true;
    void fetchArtifactBlob({
      baseUrl: config.config.vite_server_url,
      projectId,
      bucket,
      filePath: fileKey,
      signal: controller.signal,
    }).then(async (result) => {
      if (!active) return;
      if (!result.ok) {
        if (result.error.kind !== 'aborted') setError('Failed to load file content.');
        return;
      }
      if (keepsBytes(kind)) {
        setFileData(result.data);
      } else if (kind === 'image') {
        const url = URL.createObjectURL(artifactImageBlob(result.data, fileName));
        if (!active) {
          URL.revokeObjectURL(url);
          return;
        }
        setImageUrl((previous) => {
          if (previous !== undefined) URL.revokeObjectURL(previous);
          return url;
        });
      } else {
        const content = await result.data.text();
        if (!active) return;
        setOriginalContent(content);
        setEditedContent(content);
      }
    }).catch(() => {
      if (active) setError('Failed to load file content.');
    }).finally(() => {
      if (active) setLoading(false);
    });
    return () => {
      active = false;
      controller.abort();
    };
    // `fileSize`/`lastModified`, not just the key and bucket: a save that
    // overwrites this SAME object — the canvas editor's own "Save to
    // artifacts" (issue #878) route, or the preview's own inline Save —
    // changes neither the key nor the bucket, so without one of these the
    // effect never re-ran and the preview (and a canvas reopened from it)
    // kept showing the bytes fetched when the file was first opened, not
    // what was just saved (#882 CI).
  }, [kind, needsContent, bucket, fileKey, fileName, fileSize, lastModified, projectId]);

  useEffect(() => () => {
    if (imageUrl !== undefined) URL.revokeObjectURL(imageUrl);
  }, [imageUrl]);

  return {
    originalContent,
    setOriginalContent,
    editedContent,
    setEditedContent,
    imageUrl,
    fileData,
    loading,
    error,
    setError,
  };
}
