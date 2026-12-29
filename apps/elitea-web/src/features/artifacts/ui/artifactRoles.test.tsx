/**
 * The artifacts pages take their colours from the theme roles (ADR-0062
 * stage 4): the bucket panel, and the toolbar, the header, a row and the
 * footer of the file table.
 */
import { screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { Bucket } from '@/entities/bucket';
import { renderWithTheme } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { artifactGridTemplate, visibleArtifactColumns } from '../model/columns';
import type { ArtifactListItem } from '../model/types';
import { ArtifactGridHeader } from './ArtifactGridHeader';
import { ArtifactGridRow } from './ArtifactGridRow';
import { ArtifactPagination } from './ArtifactPagination';
import { ArtifactTableToolbar } from './ArtifactTableToolbar';
import { BucketFooter } from './BucketFooter';
import { BucketList } from './BucketList';
import { BucketStorageSelector } from './BucketStorageSelector';

const TEXT = /[^-]color: var\(--el-palette-role-text\)/;
const file: ArtifactListItem = { id: 'total.csv', key: 'total.csv', name: 'total.csv', kind: 'file', size: 10 };
const bucket: Bucket = { id: 'b1', name: 'reports', isPinned: false, createdAt: '2026-01-01T00:00:00Z', retentionDays: null, sizeBytes: 10 };

const expectTextRole = (element: Element): void => expect(rulesOf(element)).toMatch(TEXT);

describe('the bucket panel', () => {
  it('has the names of a bucket and of a file in the text role', () => {
    renderWithTheme(
      <BucketList
        buckets={[bucket]}
        selectedBucket="reports"
        tree={[file]}
        expandedPaths={[]}
        isTeamProject
        onSelect={vi.fn()}
        onEdit={vi.fn()}
        onManageAccess={vi.fn()}
        onPin={vi.fn()}
        onDelete={vi.fn()}
        onSelectFile={vi.fn()}
        onSelectFolder={vi.fn()}
      />,
    );
    expectTextRole(screen.getByText('reports'));
    expectTextRole(screen.getByText('total.csv'));
  });

  it('has the storage row and the name in it in the text role', () => {
    renderWithTheme(<BucketStorageSelector configurations={[]} onChange={vi.fn()} />);
    const row = screen.getByRole('button', { name: /^Storage:/ });
    expectTextRole(row);
    expectTextRole(within(row).getByText('Platform storage'));
  });

  it('has the count and the size of the footer in the text role', () => {
    renderWithTheme(<BucketFooter bucketCount={3} totalSize="10 B" />);
    expectTextRole(screen.getByText('3'));
    expectTextRole(screen.getByText('10 B'));
  });
});

describe('the toolbar of the file table', () => {
  it('has the path in the text role, and a link of it in the primary-text role under the pointer', () => {
    renderWithTheme(
      <ArtifactTableToolbar
        bucket="reports"
        breadcrumbs={[{ name: '2026', path: '2026/' }]}
        fileCount={1}
        retentionDays={null}
        query=""
        hasSelection={false}
        canRenameSelected={false}
        fileInputRef={{ current: null }}
        onQueryChange={vi.fn()}
        onBreadcrumbClick={vi.fn()}
        onFilesPicked={vi.fn()}
        onDownloadSelected={vi.fn()}
        onDeleteSelected={vi.fn()}
      />,
    );
    const link = screen.getByRole('button', { name: 'reports' });
    expect(getComputedStyle(link).color).toBe('var(--el-palette-role-text)');
    expect(rulesOf(link)).toMatch(/:hover \{[^}]*[^-]color: var\(--el-palette-role-primaryText\)/);
    expectTextRole(screen.getByText('2026'));
    expectTextRole(screen.getByTestId('KeyboardArrowRightIcon'));
  });
});

describe('the file table', () => {
  it('draws the header in the border role, with its labels in the text role', () => {
    const columns = visibleArtifactColumns(1000);
    renderWithTheme(
      <table>
        <thead>
          <ArtifactGridHeader
            columns={columns}
            gridTemplateColumns={artifactGridTemplate(columns)}
            sortField="name"
            sortDirection="asc"
            allSelected={false}
            someSelected={false}
            onSelectAll={vi.fn()}
            onSort={vi.fn()}
          />
        </thead>
      </table>,
    );
    expect(rulesOf(screen.getByRole('row'))).toContain('border: 0.0625rem solid var(--el-palette-role-border)');
    expectTextRole(screen.getByText('Last update'));
  });

  it('has the name and the values of a row in the text role', () => {
    const columns = visibleArtifactColumns(1000);
    renderWithTheme(
      <table>
        <tbody>
          <ArtifactGridRow
            item={file}
            columns={columns}
            gridTemplateColumns={artifactGridTemplate(columns)}
            values={{ size: '10 B' }}
            selected={false}
            onToggle={vi.fn()}
            onOpen={vi.fn()}
            onPreview={vi.fn()}
            onDownload={vi.fn()}
            onDelete={vi.fn()}
          />
        </tbody>
      </table>,
    );
    expectTextRole(screen.getByText('total.csv'));
    expectTextRole(screen.getByText('10 B'));
  });

  it('has the page size and the range of the footer in the text role', () => {
    renderWithTheme(<ArtifactPagination total={30} page={0} pageSize={10} onPageChange={vi.fn()} onPageSizeChange={vi.fn()} />);
    expectTextRole(screen.getByRole('button', { name: 'Rows per page: 10' }));
    expectTextRole(screen.getByText('1 - 10 of 30'));
  });
});
